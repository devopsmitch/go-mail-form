package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/devopsmitch/go-mail-form/internal/config"
	"github.com/devopsmitch/go-mail-form/internal/mail"
)

// --- Test helpers ---

func testServer(sender MailSender) *Server {
	targets := map[string]*config.Target{
		"test": {
			SMTP:       "smtps://user:pass@smtp.example.com",
			Recipients: []string{"to@example.com"},
			From:       "noreply@example.com",
			RateLimit:  &config.RateLimit{Timespan: 60, Requests: 10},
		},
		"with-key": {
			SMTP:       "smtps://user:pass@smtp.example.com",
			Recipients: []string{"to@example.com"},
			From:       "noreply@example.com",
			Key:        "secret123",
			RateLimit:  &config.RateLimit{Timespan: 60, Requests: 10},
		},
		"with-origin": {
			SMTP:       "smtps://user:pass@smtp.example.com",
			Recipients: []string{"to@example.com"},
			From:       "noreply@example.com",
			Origin:     "https://example.com",
			RateLimit:  &config.RateLimit{Timespan: 60, Requests: 10},
		},
		"with-turnstile": {
			SMTP:       "smtps://user:pass@smtp.example.com",
			Recipients: []string{"to@example.com"},
			From:       "noreply@example.com",
			RateLimit:  &config.RateLimit{Timespan: 60, Requests: 10},
		},
	}
	return New(targets, sender)
}

func noopSender() MailSender {
	return MailSenderFunc(func(ctx context.Context, target *config.Target, from, replyTo, subject, body string, attachments []mail.Attachment) error {
		return nil
	})
}

func failSender() MailSender {
	return MailSenderFunc(func(ctx context.Context, target *config.Target, from, replyTo, subject, body string, attachments []mail.Attachment) error {
		return errors.New("smtp error")
	})
}

func postForm(path string, data url.Values) *http.Request {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(data.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return r
}

func validForm() url.Values {
	return url.Values{
		"from":    {"user@example.com"},
		"subject": {"Hello"},
		"body":    {"This is a test message"},
	}
}

func assertCode(t *testing.T, w *httptest.ResponseRecorder, want int) {
	t.Helper()
	if w.Code != want {
		t.Fatalf("expected %d, got %d (body: %s)", want, w.Code, w.Body.String())
	}
}

func assertJSON(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("expected JSON content-type, got %q", ct)
	}
}

type turnstileVerifierFunc func(ctx context.Context, token, remoteIP string) (bool, error)

func (f turnstileVerifierFunc) Verify(ctx context.Context, token, remoteIP string) (bool, error) {
	return f(ctx, token, remoteIP)
}

func turnstileMock(success bool) TurnstileVerifier {
	return turnstileVerifierFunc(func(ctx context.Context, token, remoteIP string) (bool, error) {
		return success, nil
	})
}

// --- Health check ---

func TestHealthCheck(t *testing.T) {
	srv := testServer(noopSender())
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	assertCode(t, w, http.StatusOK)
}

func TestHealthCheckMethodNotAllowed(t *testing.T) {
	srv := testServer(noopSender())
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/healthz", nil))
	assertCode(t, w, http.StatusMethodNotAllowed)
}

// --- Routing ---

func TestTargetNotFound(t *testing.T) {
	srv := testServer(noopSender())
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, postForm("/nonexistent", validForm()))
	assertCode(t, w, http.StatusNotFound)
	assertJSON(t, w)
}

func TestPathTraversalRejected(t *testing.T) {
	srv := testServer(noopSender())
	// ServeMux redirects /../ paths before our handler sees them
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, postForm("/../../etc", validForm()))
	if w.Code != http.StatusMovedPermanently && w.Code != http.StatusSeeOther && w.Code != 307 {
		t.Fatalf("expected redirect, got %d", w.Code)
	}

	// Slashes in target name are rejected by our handler
	w = httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, postForm("/foo/bar", validForm()))
	assertCode(t, w, http.StatusNotFound)
}

// --- CORS ---

func TestCORSPreflight(t *testing.T) {
	srv := testServer(noopSender())
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodOptions, "/test", nil)
	srv.Handler().ServeHTTP(w, r)
	assertCode(t, w, http.StatusOK)
	if w.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatal("expected CORS allow origin *")
	}
}

// --- Auth ---

func TestAuthRequired(t *testing.T) {
	srv := testServer(noopSender())

	// No auth header
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, postForm("/with-key", validForm()))
	assertCode(t, w, http.StatusUnauthorized)
	assertJSON(t, w)

	// Wrong key
	w = httptest.NewRecorder()
	r := postForm("/with-key", validForm())
	r.Header.Set("Authorization", "Bearer wrong")
	srv.Handler().ServeHTTP(w, r)
	assertCode(t, w, http.StatusUnauthorized)

	// Correct key
	w = httptest.NewRecorder()
	r = postForm("/with-key", validForm())
	r.Header.Set("Authorization", "Bearer secret123")
	srv.Handler().ServeHTTP(w, r)
	assertCode(t, w, http.StatusOK)
}

// --- Origin ---

func TestOriginCheck(t *testing.T) {
	srv := testServer(noopSender())

	// Wrong origin
	w := httptest.NewRecorder()
	r := postForm("/with-origin", validForm())
	r.Header.Set("Origin", "https://evil.com")
	srv.Handler().ServeHTTP(w, r)
	assertCode(t, w, http.StatusForbidden)
	assertJSON(t, w)

	// Correct origin
	w = httptest.NewRecorder()
	r = postForm("/with-origin", validForm())
	r.Header.Set("Origin", "https://example.com")
	srv.Handler().ServeHTTP(w, r)
	assertCode(t, w, http.StatusOK)
}

// --- Method ---

func TestMethodNotAllowed(t *testing.T) {
	srv := testServer(noopSender())
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/test", nil))
	assertCode(t, w, http.StatusMethodNotAllowed)
	assertJSON(t, w)
}

// --- Antispam ---

func TestHoneypotRejects(t *testing.T) {
	srv := testServer(failSender()) // would fail if actually called
	form := validForm()
	form.Set("_gotcha", "bot-filled-this")
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, postForm("/test", form))
	assertCode(t, w, http.StatusOK)
}

func TestTurnstileRejectsInvalidToken(t *testing.T) {
	srv := testServer(noopSender())
	srv.Turnstile["with-turnstile"] = turnstileMock(false)
	form := validForm()
	form.Set("cf-turnstile-response", "bad-token")
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, postForm("/with-turnstile", form))
	assertCode(t, w, http.StatusForbidden)
	assertJSON(t, w)
}

func TestTurnstileAcceptsValidToken(t *testing.T) {
	srv := testServer(noopSender())
	srv.Turnstile["with-turnstile"] = turnstileMock(true)
	form := validForm()
	form.Set("cf-turnstile-response", "valid-token")
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, postForm("/with-turnstile", form))
	assertCode(t, w, http.StatusOK)
}

func TestTurnstileSkippedWhenNotConfigured(t *testing.T) {
	// "test" target has no turnstile config — should work without the field
	srv := testServer(noopSender())
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, postForm("/test", validForm()))
	assertCode(t, w, http.StatusOK)
}

// --- Validation ---

func TestValidation(t *testing.T) {
	tests := []struct {
		name    string
		form    url.Values
		wantErr string
	}{
		{"missing subject", url.Values{"body": {"hello world"}}, "subject"},
		{"missing body", url.Values{"subject": {"Hi"}}, "body"},
		{"short subject", url.Values{"subject": {"H"}, "body": {"hello world"}}, "subject"},
		{"short body", url.Values{"subject": {"Hello"}, "body": {"hi"}}, "body"},
		{"bad email", url.Values{"from": {"not-an-email"}, "subject": {"Hello"}, "body": {"hello world"}}, "from"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := testServer(noopSender())
			w := httptest.NewRecorder()
			srv.Handler().ServeHTTP(w, postForm("/test", tt.form))
			assertCode(t, w, http.StatusUnprocessableEntity)
			assertJSON(t, w)
			var resp map[string]any
			json.NewDecoder(w.Body).Decode(&resp)
			problems := resp["problems"].([]any)
			found := false
			for _, p := range problems {
				if p.(map[string]any)["field"] == tt.wantErr {
					found = true
				}
			}
			if !found {
				t.Fatalf("expected problem for field %q, got %v", tt.wantErr, resp)
			}
		})
	}
}

// --- Send ---

func TestSuccessfulSend(t *testing.T) {
	srv := testServer(noopSender())
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, postForm("/test", validForm()))
	assertCode(t, w, http.StatusOK)
}

func TestSendFailure(t *testing.T) {
	srv := testServer(failSender())
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, postForm("/test", validForm()))
	assertCode(t, w, http.StatusInternalServerError)
	assertJSON(t, w)
}

func capturingSender(got *struct{ subject, body string }) MailSender {
	return MailSenderFunc(func(ctx context.Context, target *config.Target, from, replyTo, subject, body string, attachments []mail.Attachment) error {
		got.subject, got.body = subject, body
		return nil
	})
}

func TestJSONBody(t *testing.T) {
	var got struct{ subject, body string }
	srv := testServer(capturingSender(&got))
	payload := `{"from":"user@example.com","subject":"Hello","body":"This is a test message"}`
	r := httptest.NewRequest(http.MethodPost, "/test", strings.NewReader(payload))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, r)
	assertCode(t, w, http.StatusOK)
	if got.subject != "Hello" {
		t.Fatalf("subject = %q", got.subject)
	}
}

func TestMalformedJSON(t *testing.T) {
	srv := testServer(noopSender())
	r := httptest.NewRequest(http.MethodPost, "/test", strings.NewReader("{nope"))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, r)
	assertCode(t, w, http.StatusBadRequest)
}

func TestHTMLEscapedInSenderLine(t *testing.T) {
	var got struct{ subject, body string }
	srv := testServer(capturingSender(&got))
	form := validForm()
	form.Set("name", `<script>alert(1)</script>`)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, postForm("/test", form))
	assertCode(t, w, http.StatusOK)
	if strings.Contains(got.body, "<script>") {
		t.Fatalf("name not escaped: %s", got.body)
	}
}

func TestRequestTooLarge(t *testing.T) {
	srv := testServer(noopSender())
	form := validForm()
	form.Set("body", strings.Repeat("a", maxRequestBytes+1))
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, postForm("/test", form))
	assertCode(t, w, http.StatusRequestEntityTooLarge)
}

func TestSubjectPrefixCountsTowardLimit(t *testing.T) {
	srv := testServer(noopSender())
	form := validForm()
	form.Set("subjectPrefix", strings.Repeat("a", 300))
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, postForm("/test", form))
	assertCode(t, w, http.StatusUnprocessableEntity)
}

func TestClientIPTrustedHeader(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r.RemoteAddr = "10.0.0.1:1234"
	r.Header.Set("X-Forwarded-For", "6.6.6.6, 203.0.113.9")
	if got := clientIP(r, "X-Forwarded-For"); got != "203.0.113.9" {
		t.Fatalf("got %q, want last entry", got)
	}
	r.Header.Set("X-Forwarded-For", "not-an-ip")
	if got := clientIP(r, "X-Forwarded-For"); got != "10.0.0.1" {
		t.Fatalf("got %q, want fallback to RemoteAddr", got)
	}
}

func TestTooManyAttachments(t *testing.T) {
	srv := testServer(noopSender())
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range validForm() {
		mw.WriteField(k, v[0])
	}
	for i := 0; i <= maxAttachments; i++ {
		fw, _ := mw.CreateFormFile("file"+strconv.Itoa(i), "a.txt")
		fw.Write([]byte("x"))
	}
	mw.Close()
	r := httptest.NewRequest(http.MethodPost, "/test", &buf)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, r)
	assertCode(t, w, http.StatusRequestEntityTooLarge)
}
