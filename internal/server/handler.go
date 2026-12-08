package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/mail"
	"strings"

	"github.com/devopsmitch/go-mail-form/internal/antispam"
	mailpkg "github.com/devopsmitch/go-mail-form/internal/mail"
)

const (
	maxRequestBytes = 10 << 20
	maxAttachments  = 5
	maxSubjectLen   = 255
)

// clientIP uses the last header entry, since earlier ones can be client-supplied.
func clientIP(r *http.Request, trustedHeader string) string {
	if trustedHeader != "" {
		if v := r.Header.Get(trustedHeader); v != "" {
			parts := strings.Split(v, ",")
			ip := strings.TrimSpace(parts[len(parts)-1])
			if net.ParseIP(ip) != nil {
				return ip
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func sanitizeFilename(name string) string {
	return strings.Map(func(r rune) rune {
		if r == '"' || r == '\\' || r == '\r' || r == '\n' {
			return '_'
		}
		return r
	}, name)
}

func jsonError(w http.ResponseWriter, code int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": message})
}

func (s *Server) mailHandler(w http.ResponseWriter, r *http.Request) {
	targetName := strings.TrimPrefix(r.URL.Path, "/")
	if targetName == "" || targetName == "healthz" || strings.Contains(targetName, "/") {
		jsonError(w, http.StatusNotFound, "not found")
		return
	}

	target, ok := s.Targets[targetName]
	if !ok {
		jsonError(w, http.StatusNotFound, "target not found")
		return
	}

	if cors(target, w, r) {
		return
	}
	if !checkAuth(target, r) {
		redirectOrJSON(target, w, r, http.StatusUnauthorized, "unauthorized")
		return
	}
	if !checkOrigin(target, r) {
		redirectOrJSON(target, w, r, http.StatusForbidden, "origin not allowed")
		return
	}
	if r.Method != http.MethodPost {
		jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	ip := clientIP(r, s.TrustedHeader)
	if !s.rateLimitAllow(targetName, ip) {
		redirectOrJSON(target, w, r, http.StatusTooManyRequests, "rate limit exceeded")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBytes)
	field, err := parseFields(r)
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			redirectOrJSON(target, w, r, http.StatusRequestEntityTooLarge, "request too large")
			return
		}
		redirectOrJSON(target, w, r, http.StatusBadRequest, "bad request")
		return
	}

	from := field("from")
	name := field("name")
	subjectPrefix := field("subjectPrefix")
	subject := field("subject")
	body := field("body")

	if antispam.Honeypot(field("_gotcha")) {
		redirectOrJSON(target, w, r, http.StatusOK, "ok")
		return
	}

	if verifier, ok := s.Turnstile[targetName]; ok {
		token := field("cf-turnstile-response")
		ok, err := verifier.Verify(r.Context(), token, ip)
		if err != nil {
			log.Printf("[!] Turnstile verification error for target %s: %v", targetName, err)
			redirectOrJSON(target, w, r, http.StatusInternalServerError, "captcha verification failed")
			return
		}
		if !ok {
			redirectOrJSON(target, w, r, http.StatusForbidden, "captcha verification failed")
			return
		}
	}

	if problems := validateFields(from, subjectPrefix, subject, body); len(problems) > 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		if err := json.NewEncoder(w).Encode(map[string]any{
			"error":    "validation_error",
			"problems": problems,
		}); err != nil {
			log.Printf("[!] Failed to encode validation response: %v", err)
		}
		return
	}

	// target.From is required and validated at load time.
	emailFrom := target.From

	var replyTo string
	if from != "" {
		replyTo = mailpkg.FormatFrom(from, name)
	}

	fullSubject := target.SubjectPrefix + subjectPrefix + subject

	var attachments []mailpkg.Attachment
	if r.MultipartForm != nil {
		count := 0
		for _, fileHeaders := range r.MultipartForm.File {
			count += len(fileHeaders)
		}
		if count > maxAttachments {
			redirectOrJSON(target, w, r, http.StatusRequestEntityTooLarge, "too many attachments")
			return
		}
	}
	defer func() {
		for _, att := range attachments {
			if c, ok := att.Data.(io.Closer); ok {
				c.Close()
			}
		}
	}()
	if r.MultipartForm != nil {
		for _, fileHeaders := range r.MultipartForm.File {
			for _, fh := range fileHeaders {
				f, err := fh.Open()
				if err != nil {
					redirectOrJSON(target, w, r, http.StatusBadRequest, "failed to read attachment")
					return
				}
				attachments = append(attachments, mailpkg.Attachment{
					Filename:    sanitizeFilename(fh.Filename),
					ContentType: fh.Header.Get("Content-Type"),
					Data:        f,
				})
			}
		}
	}
	if from != "" {
		sender := html.EscapeString(from)
		if name != "" {
			sender = html.EscapeString(name) + " (" + sender + ")"
		}
		body = fmt.Sprintf("%s submitted the following via your website:\n\n%s", sender, body)
	}

	if err := s.Sender.SendMail(r.Context(), target, emailFrom, replyTo, fullSubject, body, attachments); err != nil {
		log.Printf("[!] Error sending email for target %s: %v", targetName, err)
		redirectOrJSON(target, w, r, http.StatusInternalServerError, "email sending failed")
		return
	}

	log.Printf("Email sent successfully (target: %s)", targetName)
	redirectOrJSON(target, w, r, http.StatusOK, "ok")
}

// parseFields returns a field lookup for JSON (flat object) or form bodies.
func parseFields(r *http.Request) (func(string) string, error) {
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt == "application/json" {
		var m map[string]any
		if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
			return nil, err
		}
		return func(k string) string {
			v, _ := m[k].(string)
			return v
		}, nil
	}

	// ParseForm first: ParseMultipartForm swallows size-limit errors on non-multipart bodies.
	if err := r.ParseForm(); err != nil {
		return nil, err
	}
	if err := r.ParseMultipartForm(32 << 20); err != nil && !errors.Is(err, http.ErrNotMultipart) {
		return nil, err
	}
	return r.FormValue, nil
}

func validateFields(from, subjectPrefix, subject, body string) []map[string]string {
	var problems []map[string]string

	if from != "" {
		if _, err := mail.ParseAddress(from); err != nil {
			problems = append(problems, map[string]string{"field": "from", "error": "invalid email address"})
		}
	}
	subject = strings.TrimSpace(subject)
	if len(subject) < 2 || len(subjectPrefix)+len(subject) > maxSubjectLen {
		problems = append(problems, map[string]string{"field": "subject", "error": "required, 2-255 characters"})
	}
	body = strings.TrimSpace(body)
	if len(body) < 5 || len(body) > 32000 {
		problems = append(problems, map[string]string{"field": "body", "error": "required, 5-32000 characters"})
	}
	return problems
}
