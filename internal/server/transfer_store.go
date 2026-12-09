// ABOUTME: Durable per-artefact transfer state shared by the webhook and timer.
// ABOUTME: A separate flock survives atomic replacement of the JSON record.
package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

const (
	fetchStage      = "download"
	streamStage     = "stream"
	attachmentStage = "attachment"
	retainedStage   = "retention"
	finishedStage   = "finished"
	stoppedStage    = "stopped"
)

var retryOffsets = [...]time.Duration{5 * time.Minute, time.Hour, 3 * time.Hour, 12 * time.Hour, 22 * time.Hour}

type attemptState struct {
	First    time.Time
	Count    int
	Next     time.Time
	InFlight bool
}

func (a *attemptState) begin(now time.Time) {
	if a.Count == 0 {
		a.First = now
	}
	a.Count++
	a.InFlight = true
}

// Slots refer to the first attempt. A catch-up consumes all elapsed offsets.
func (a *attemptState) failed(now time.Time) bool {
	a.InFlight = false
	for _, offset := range retryOffsets {
		due := a.First.Add(offset)
		if due.After(now) {
			a.Next = due
			return true
		}
	}
	a.Next = time.Time{}
	return false
}

type transferReport struct {
	ID, Subject, Body, LastFailure string
	Date                           time.Time
	Mail                           attemptState
	State                          string
}
type transferJob struct {
	ID, Room, Session, Kind, Filename, Source, Stage string
	Deadline                                         time.Time
	Attempt                                          attemptState
	Receipt                                          *RecordingLogEntry
	Reports                                          []transferReport
	Problem                                          string
}

func transferID(s string) string          { sum := sha256.Sum256([]byte(s)); return hex.EncodeToString(sum[:]) }
func transferRoot(cfg Config) string      { return filepath.Join(cfg.DataDir, "transfers") }
func jobDir(cfg Config, id string) string { return filepath.Join(transferRoot(cfg), "jobs", id) }
func withFileLock(path string, wait bool, fn func() error) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer file.Close()
	flags := syscall.LOCK_EX
	if !wait {
		flags |= syscall.LOCK_NB
	}
	if err = syscall.Flock(int(file.Fd()), flags); err != nil {
		if !wait && errors.Is(err, syscall.EWOULDBLOCK) {
			return nil
		}
		return err
	}
	return fn()
}

// Callers serialize writers at path. Fsync both the data and the rename.
func storeJSON(path string, value any) error {
	b, err := json.Marshal(value)
	if err != nil {
		return err
	}
	tmp := path + ".new"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(b)
	err = errors.Join(writeErr, f.Sync(), f.Close())
	if err != nil {
		return err
	}
	if err = os.Rename(tmp, path); err != nil {
		return err
	}
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}
func (j *transferJob) save(dir string) error { return storeJSON(filepath.Join(dir, "job.json"), j) }
func recordMeetingEnd(cfg Config, session string, stamp int64) error {
	dir := filepath.Join(transferRoot(cfg), "sessions")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	path := filepath.Join(dir, transferID(session))
	return withFileLock(path+".lock", true, func() error {
		var prior int64
		err := readJSON(path, &prior)
		if err == nil && prior <= stamp {
			return nil
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return storeJSON(path, stamp)
	})
}
func (j *transferJob) cutoff(cfg Config) (time.Time, error) {
	var stamp int64
	err := readJSON(filepath.Join(transferRoot(cfg), "sessions", transferID(j.Session)), &stamp)
	if errors.Is(err, os.ErrNotExist) {
		return j.Deadline, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	end := time.UnixMilli(stamp).Add(24 * time.Hour)
	if end.Before(j.Deadline) {
		return end, nil
	}
	return j.Deadline, nil
}
func createJob(cfg Config, j *transferJob) (bool, error) {
	dir := jobDir(cfg, j.ID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return false, err
	}
	// Admission never waits for a network operation under the worker's lock.
	created := false
	err := withFileLock(filepath.Join(dir, "admit.lock"), true, func() error {
		_, err := os.Stat(filepath.Join(dir, "job.json"))
		if err == nil {
			return nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := j.save(dir); err != nil {
			return err
		}
		created = true
		return nil
	})
	return created, err
}
func (j *transferJob) report(now time.Time, stage string, count int, result, detail string) {
	id := fmt.Sprintf("%s.%s.%d.%s", j.ID, stage, count, result)
	subject := fmt.Sprintf("Meet %s: %s %s %s (attempt %d)", j.Room, j.Kind, stage, result, count)
	j.Reports = append(j.Reports, transferReport{ID: id, Subject: subject, Body: subject + "\r\n" + detail, Date: now, State: "pending"})
}
