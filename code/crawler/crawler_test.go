package crawler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestAnalyzeDraftReport(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "<html><body>ok</body></html>")
	}))
	defer srv.Close()

	data, err := Analyze(context.Background(), Options{
		URL:        srv.URL,
		HTTPClient: srv.Client(),
		IndentJSON: true,
	})
	if err != nil {
		t.Fatalf("Analyze() error: %v", err)
	}

	var report Report
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatalf("unmarshal report: %v", err)
	}

	if report.RootURL != srv.URL {
		t.Errorf("root_url = %q, want %q", report.RootURL, srv.URL)
	}
	if report.GeneratedAt == "" {
		t.Error("generated_at is empty")
	}
	if len(report.Pages) != 1 {
		t.Fatalf("len(pages) = %d, want 1", len(report.Pages))
	}
	page := report.Pages[0]
	if page.URL != srv.URL {
		t.Errorf("page.url = %q, want %q", page.URL, srv.URL)
	}
	if page.HTTPStatus != http.StatusOK {
		t.Errorf("page.http_status = %d, want %d", page.HTTPStatus, http.StatusOK)
	}
	if page.Status != "ok" || page.Error != "" {
		t.Errorf("page.status = %q, page.error = %q, want ok and empty", page.Status, page.Error)
	}
}

func TestAnalyzeNetworkError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close() // сервер закрыт — любой запрос приведёт к сетевой ошибке

	data, err := Analyze(context.Background(), Options{
		URL:        url,
		HTTPClient: &http.Client{},
		Timeout:    500 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("network error must go into report, not fail Analyze: %v", err)
	}

	var report Report
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatalf("unmarshal report: %v", err)
	}
	if len(report.Pages) != 1 || report.Pages[0].Status != "error" {
		t.Fatalf("pages = %+v, want one page with status error", report.Pages)
	}
}

func TestAnalyzeRetries(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) <= 2 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = fmt.Fprint(w, "<html>recovered</html>")
	}))
	defer srv.Close()

	data, err := Analyze(context.Background(), Options{
		URL:        srv.URL,
		Retries:    2,
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("Analyze() error: %v", err)
	}

	var report Report
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatalf("unmarshal report: %v", err)
	}
	if got := calls.Load(); got != 3 {
		t.Errorf("requests made = %d, want 3 (2 retries)", got)
	}
	if report.Pages[0].Status != "ok" {
		t.Errorf("page.status = %q, want ok after retry", report.Pages[0].Status)
	}
}

func TestAnalyzeValidation(t *testing.T) {
	if _, err := Analyze(context.Background(), Options{URL: ""}); err == nil {
		t.Error("want error for empty url")
	}
	if _, err := Analyze(context.Background(), Options{URL: "not-a-url"}); err == nil {
		t.Error("want error for invalid url")
	}
}
