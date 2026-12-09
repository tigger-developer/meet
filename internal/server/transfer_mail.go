// ABOUTME: Formats Meet status/attachment messages and submits them to Exodan.
// ABOUTME: A submission result describes relay queue acceptance, not delivery.
package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/mail"
	"net/textproto"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

var errUnknownMail = errors.New("mail acceptance is unknown")

func bareMailbox(value string) bool {
	addr, err := mail.ParseAddress(value)
	return err == nil && addr.Address == value && addr.Name == "" && !strings.HasPrefix(value, "-") && !strings.ContainsAny(value, "\r\n<>, \t")
}
func submitReport(recipient string, report transferReport, attachment, name string) error {
	path := os.Getenv("SENDMAIL_PATH")
	if !bareMailbox(recipient) || !filepath.IsAbs(path) {
		return errors.New("invalid local mail configuration")
	}
	raw, err := os.ReadFile(os.Getenv("MAIL_DEFAULT_SENDER_PATH"))
	if err != nil {
		return errors.New("default mail sender unavailable")
	}
	sender := strings.TrimSpace(string(raw))
	_, domain, _ := strings.Cut(sender, "@")
	if !bareMailbox(sender) || !strings.EqualFold(domain, os.Getenv("MAIL_DEFAULT_SENDER_DOMAIN")) {
		return errors.New("invalid local mail sender")
	}
	var file *os.File
	if attachment != "" {
		file, err = os.Open(attachment)
		if err != nil {
			return errors.New("staged attachment unavailable")
		}
		defer file.Close()
	}
	// Stream MIME to the adapter: the host applies its configured limit to the
	// encoded message. A large transcript does not consume its size in RAM.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "--from", sender, recipient)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return errors.New("cannot open local mail input")
	}
	var diagnostic limitedDiagnostic
	cmd.Stderr = &diagnostic
	if err = cmd.Start(); err != nil {
		stdin.Close()
		return errors.New("local mail adapter unavailable")
	}
	msgErr := writeTransferMessage(stdin, sender, recipient, domain, report, file, name)
	closeErr := stdin.Close()
	result := cmd.Wait()
	if result != nil {
		detail := strings.ToLower(diagnostic.String())
		if ctx.Err() != nil || strings.Contains(detail, "unknown") || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() < 0 {
			return errUnknownMail
		}
		if strings.Contains(detail, "too large") || strings.Contains(detail, "size limit") {
			return errors.New("encoded attachment exceeds relay limit")
		}
		return errors.New("local mail submission failed")
	}
	if msgErr != nil || closeErr != nil {
		return errUnknownMail
	}
	return nil
}

type limitedDiagnostic struct{ data bytes.Buffer }

func (w *limitedDiagnostic) String() string { return w.data.String() }

func (w *limitedDiagnostic) Write(p []byte) (int, error) {
	n := len(p)
	if left := 512 - w.data.Len(); left > 0 {
		_, _ = w.data.Write(p[:min(left, n)])
	}
	return n, nil
}
func writeTransferMessage(message io.Writer, sender, recipient, domain string, report transferReport, f *os.File, name string) error {
	_, err := fmt.Fprintf(message, "From: %s\r\nTo: %s\r\nDate: %s\r\nMessage-ID: <%s@%s>\r\nSubject: %s\r\nMIME-Version: 1.0\r\n", sender, recipient, report.Date.UTC().Format(time.RFC1123Z), report.ID, domain, mime.QEncoding.Encode("UTF-8", report.Subject))
	if err != nil {
		return err
	}
	if f == nil {
		_, err = fmt.Fprintf(message, "Content-Type: text/plain; charset=UTF-8\r\n\r\n%s\r\n", report.Body)
		return err
	}
	mw := multipart.NewWriter(message)
	if _, err = fmt.Fprintf(message, "Content-Type: multipart/mixed; boundary=%q\r\n\r\n", mw.Boundary()); err != nil {
		return err
	}
	text, err := mw.CreatePart(textproto.MIMEHeader{"Content-Type": {"text/plain; charset=UTF-8"}})
	if err != nil {
		return err
	}
	if _, err = io.WriteString(text, report.Body); err != nil {
		return err
	}
	part, err := mw.CreatePart(textproto.MIMEHeader{"Content-Type": {"application/octet-stream"}, "Content-Disposition": {mime.FormatMediaType("attachment", map[string]string{"filename": name})}, "Content-Transfer-Encoding": {"base64"}})
	if err != nil {
		return err
	}
	// 57 input bytes make one RFC 2045 line of 76 encoded characters.
	var line [57]byte
	for {
		n, readErr := io.ReadFull(f, line[:])
		if n > 0 {
			if _, err = fmt.Fprintln(part, base64.StdEncoding.EncodeToString(line[:n])+"\r"); err != nil {
				return err
			}

		}
		if readErr == io.EOF || readErr == io.ErrUnexpectedEOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	return mw.Close()
}
