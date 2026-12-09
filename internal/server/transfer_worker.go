// ABOUTME: Processes authenticated artefacts and records each attempt with its status mail.
// ABOUTME: The same job worker runs on immediate webhook dispatch and timer polls.
package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var safeTransferName = regexp.MustCompile("[^A-Za-z0-9._-]+")

func (s *Server) acceptTransfer(w http.ResponseWriter, p webhookPayload, room, kind string) {
	if !bareMailbox(s.cfg.NotificationRecipient) {
		http.Error(w, "invalid recording notification recipient", http.StatusServiceUnavailable)
		return
	}
	if s.cfg.WebhookToken == "" {
		http.Error(w, "webhook authentication unavailable", 503)
		return
	}
	if p.Timestamp <= 0 || p.SessionID == "" || p.IdempotencyKey == "" {
		http.Error(w, "missing transfer identity or timestamp", 400)
		return
	}
	if kind == "" {
		if err := recordMeetingEnd(s.cfg, p.SessionID, p.Timestamp); err != nil {
			http.Error(w, "cannot persist meeting end", 503)
			return
		}
		w.WriteHeader(200)
		return
	}
	var data downloadEventData
	if err := decodeEventData(p, &data); err != nil {
		http.Error(w, "invalid download event", 400)
		return
	}
	room = safeTransferName.ReplaceAllString(room, "_")
	if room == "" || len(room) > 120 {
		http.Error(w, "invalid room", 400)
		return
	}
	if data.StartTimestamp <= 0 {
		data.StartTimestamp = p.Timestamp
	}
	nameData := data
	sourceURL, err := url.Parse(data.PreAuthenticatedLink)
	if err != nil {
		http.Error(w, "invalid source", 400)
		return
	}
	nameData.PreAuthenticatedLink = sourceURL.Path
	name := safeTransferName.ReplaceAllString(buildFilename(room, kind, nameData), "_")
	if len(name) > 180 {
		http.Error(w, "invalid artefact filename", 400)
		return
	}
	deadline := time.UnixMilli(p.Timestamp).UTC().Add(24 * time.Hour)
	if data.LinkExpiration > 0 {
		expiry := time.UnixMilli(data.LinkExpiration)
		if expiry.Before(deadline) {
			deadline = expiry
		}
	}
	job := transferJob{ID: transferID(p.IdempotencyKey), Room: room, Session: p.SessionID, Kind: kind, Filename: name, Source: data.PreAuthenticatedLink, Deadline: deadline, Stage: fetchStage}
	created, err := createJob(s.cfg, &job)
	if err != nil {
		s.logger.Error("persisting transfer failed", "job", job.ID, "error", err)
		http.Error(w, "cannot persist transfer", 503)
		return
	}
	w.WriteHeader(http.StatusOK)
	if !created {
		return
	}
	go func() {
		var stats pollStats
		if err := runTransfer(s.cfg, job.ID, &stats); err != nil {
			s.logger.Error("immediate transfer attempt", "job", job.ID, "error", err)
		}
	}()
}
func decodeEventData(p webhookPayload, d *downloadEventData) error {
	if err := json.Unmarshal(p.Data, d); err != nil {
		return err
	}
	u, err := url.Parse(d.PreAuthenticatedLink)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return errors.New("invalid source URL")
	}
	return nil
}
func fetchFile(source, dir, filename string, timeout time.Duration) error {
	client := http.Client{Timeout: timeout}
	res, err := client.Get(source)
	if err != nil {
		return errors.New("source GET failed")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("source HTTP %d", res.StatusCode)
	}
	temp := filepath.Join(dir, "partial")
	f, err := os.OpenFile(temp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	n, copyErr := io.Copy(f, res.Body)
	if copyErr != nil {
		copyErr = errors.Join(copyErr, f.Truncate(0))
	}
	err = errors.Join(copyErr, f.Sync(), f.Close())
	if err != nil {
		return fmt.Errorf("download copy: %w", err)
	}
	if n == 0 {
		return errors.New("empty source response")
	}
	return os.Rename(temp, filepath.Join(dir, filename))
}

type pollStats struct{ Attempts, Submitted, Failures, Inspection int }

func transferNow(cfg Config) time.Time {
	if cfg.Now != nil {
		return cfg.Now().UTC()
	}
	return time.Now().UTC()
}
func runTransfer(cfg Config, id string, stats *pollStats) error {
	dir := jobDir(cfg, id)
	return withFileLock(filepath.Join(dir, "worker.lock"), false, func() error {
		var j transferJob
		err := readJSON(filepath.Join(dir, "job.json"), &j)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if id != j.ID {
			return errors.New("inconsistent transfer identity")
		}
		if j.Stage == finishedStage && len(j.Reports) == 0 {
			return nil
		}
		defer func() {
			if j.Stage == stoppedStage {
				stats.Inspection++
			}
			for _, report := range j.Reports {
				if report.State == "unknown" || report.State == "exhausted" {
					stats.Inspection++
				}
			}
		}()
		var passErr error
		for j.Stage == fetchStage || j.Stage == streamStage || j.Stage == attachmentStage {
			now := transferNow(cfg)
			if j.Stage == fetchStage {
				// Publication by rename proves the previous GET reached EOF and synced.
				// Recover a complete local file even if the source has since expired.
				if j.Attempt.InFlight {
					if _, err := os.Stat(filepath.Join(dir, j.Filename)); err == nil {
						j.advance(now, fetchStage)
						if err = j.save(dir); err != nil {
							return err
						}
						continue
					} else if !errors.Is(err, os.ErrNotExist) {
						return err
					}
				}
				cutoff, err := j.cutoff(cfg)
				if err != nil {
					return err
				}
				if cutoff.Before(j.Deadline) {
					j.Deadline = cutoff
					if err = j.save(dir); err != nil {
						return err
					}
				}
				if !now.Before(cutoff) {
					j.stop(now, "source expired")
					j.Source = ""
					if err = j.save(dir); err != nil {
						return err
					}
					break
				}
			}
			if j.Attempt.InFlight && j.Stage != fetchStage {
				j.stop(now, "remote acceptance unknown; inspection required")
				if err = j.save(dir); err != nil {
					return err
				}
				break
			}
			if j.Attempt.InFlight { // A source GET is safe to repeat after interruption.
				j.recordFailure(now, errors.New("source attempt interrupted"))
				if err = j.save(dir); err != nil {
					return err
				}
				break
			}
			if j.Attempt.Next.After(now) {
				break
			}
			stage := j.Stage
			j.Attempt.begin(now)
			stats.Attempts++
			if err = j.save(dir); err != nil {
				return err
			}
			var outcome error
			switch stage {
			case fetchStage:
				outcome = fetchFile(j.Source, dir, j.Filename, min(30*time.Minute, j.Deadline.Sub(now)))
			case streamStage:
				outcome = j.sendStream(cfg, dir)
			case attachmentStage:
				report := j.attachment(now)
				outcome = submitReport(cfg.NotificationRecipient, report, filepath.Join(dir, j.Filename), j.Filename)
				if outcome == nil {
					stats.Submitted++
				}
			}
			now = transferNow(cfg)
			if outcome != nil {
				stats.Failures++
				passErr = errors.Join(passErr, outcome)
				if errors.Is(outcome, errUnknownMail) || errors.Is(outcome, errUnknownStream) {
					j.stop(now, "remote acceptance unknown; inspection required")
				} else {
					j.recordFailure(now, outcome)
				}
			} else {
				j.advance(now, stage)
			}
			if err = j.save(dir); err != nil {
				return err
			}
			// Submit this result promptly even if the following transfer takes hours.
			mailErr := j.sendReports(cfg, dir, stats)
			if mailErr != nil {
				passErr = errors.Join(passErr, mailErr)
				// Reload after an outbox write error before advancing a stage.
				if err := readJSON(filepath.Join(dir, "job.json"), &j); err != nil {
					return errors.Join(passErr, err)
				}
			}
			if outcome != nil {
				break
			}
		}
		if j.Stage == retainedStage {
			if err := j.retain(cfg, dir); err != nil {
				return errors.Join(passErr, err)
			}
			j.Stage = finishedStage
			if err = j.save(dir); err != nil {
				return err
			}
		}
		return errors.Join(passErr, j.sendReports(cfg, dir, stats))
	})
}
func (j *transferJob) stop(now time.Time, reason string) {
	j.report(now, j.Stage, j.Attempt.Count, "failed", reason)
	j.Problem = reason
	if j.Stage == fetchStage {
		j.Source = ""
	}
	j.Stage = stoppedStage
	j.Attempt.InFlight = false
}
func (j *transferJob) recordFailure(now time.Time, err error) {
	canRetry := j.Attempt.failed(now)
	if canRetry && j.Stage == fetchStage && !j.Attempt.Next.Before(j.Deadline) {
		canRetry = false
	}
	if !canRetry {
		j.stop(now, err.Error()+"; no retries remain before the limit or expiry")
		return
	}
	j.report(now, j.Stage, j.Attempt.Count, "failed", err.Error()+"; next attempt "+j.Attempt.Next.UTC().Format(time.RFC3339))
}
func (j *transferJob) advance(now time.Time, stage string) {
	switch stage {
	case fetchStage:
		j.report(now, stage, j.Attempt.Count, "succeeded", "Source downloaded. The destination attempt is due immediately.")
		j.Source = ""
		if j.Kind == "recording" {
			j.Stage = streamStage
		} else {
			j.Stage = attachmentStage
		}
	case streamStage:
		j.report(now, stage, j.Attempt.Count, "succeeded", j.Receipt.PlaybackURL+"\r\nUpload complete. No further upload is due.")
		j.Stage = retainedStage
	case attachmentStage:
		j.Stage = retainedStage
	}
	j.Attempt = attemptState{}
}
func (j *transferJob) attachment(now time.Time) transferReport {
	subject := fmt.Sprintf("Meet %s: %s attachment (attempt %d)", j.Room, j.Kind, j.Attempt.Count)
	return transferReport{ID: fmt.Sprintf("%s.attachment.%d", j.ID, j.Attempt.Count), Subject: subject, Body: subject + "\r\nThe downloaded file is attached. This submission completes delivery to the local relay.", Date: now}
}
func (j *transferJob) sendReports(cfg Config, dir string, stats *pollStats) error {
	var failures error
	for i := range j.Reports {
		r := &j.Reports[i]
		now := transferNow(cfg)
		if r.State != "pending" || r.Mail.Next.After(now) {
			continue
		}
		if r.Mail.InFlight {
			r.State = "unknown"
			r.LastFailure = "interrupted during submission"
			if err := j.save(dir); err != nil {
				return err
			}
			continue
		}
		r.Mail.begin(now)
		if err := j.save(dir); err != nil {
			return err
		}
		err := submitReport(cfg.NotificationRecipient, *r, "", "")
		switch {
		case err == nil:
			r.State = "accepted"
			stats.Submitted++
		case errors.Is(err, errUnknownMail):
			r.State = "unknown"
		case !r.Mail.failed(transferNow(cfg)):
			r.State = "exhausted"
		}
		r.Mail.InFlight = false
		if err != nil {
			r.LastFailure = err.Error()
			stats.Failures++
			failures = errors.Join(failures, err)
		}
		if err := j.save(dir); err != nil {
			return err
		}
	}
	return failures
}
func (j *transferJob) sendStream(cfg Config, dir string) error {
	if cfg.Stream == nil {
		return errors.New("Stream configuration unavailable")
	}
	result, err := cfg.Stream.Upload(filepath.Join(dir, j.Filename))
	if err != nil {
		if errors.Is(err, errUnknownStream) {
			return errUnknownStream
		}
		return errors.New("Stream upload failed")
	}
	j.Receipt = &RecordingLogEntry{Timestamp: transferNow(cfg), Room: j.Room, SessionID: j.Session, StreamUID: result.UID, PlaybackURL: strings.TrimRight(cfg.PlayerBaseURL, "/") + "/" + result.UID, ScheduledDeletion: result.ScheduledDeletion}
	return nil
}
func (j *transferJob) retain(cfg Config, dir string) error {
	if j.Receipt != nil {
		err := withFileLock(filepath.Join(cfg.DataDir, "recordings.lock"), true, func() error {
			log, err := openRecordingsLog(cfg.DataDir)
			if err != nil {
				return err
			}
			rows, err := log.All()
			if err != nil {
				return err
			}
			for _, r := range rows {
				if r.StreamUID == j.Receipt.StreamUID {
					return nil
				}
			}
			return log.Append(*j.Receipt)
		})
		if err != nil {
			return err
		}
	}
	dest := filepath.Join(cfg.DataDir, "uploaded")
	if err := os.MkdirAll(dest, 0700); err != nil {
		return err
	}
	path := filepath.Join(dest, j.ID+"_"+j.Filename)
	if _, err := os.Stat(path); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.Rename(filepath.Join(dir, j.Filename), path)
}
