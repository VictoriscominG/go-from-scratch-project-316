package crawler_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"code/code/crawler"
)

// roundTripFunc — обёртка, чтобы подсунуть свой транспорт в http.Client.
// Так тестируем HTTP без реальной сети.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

// fakeClient делает http.Client с подменённым транспортом.
func fakeClient(fn roundTripFunc) *http.Client {
	return &http.Client{Transport: fn}
}

// decodeReport разбирает JSON-отчёт.
func decodeReport(t *testing.T, data []byte) crawler.Report {
	t.Helper()
	var report crawler.Report
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatalf("unmarshal report: %v", err)
	}
	return report
}

// requireSinglePage проверяет, что страница ровно одна, и возвращает её.
func requireSinglePage(t *testing.T, report crawler.Report) crawler.PageResult {
	t.Helper()
	if len(report.Pages) != 1 {
		t.Fatalf("len(pages) = %d, want 1", len(report.Pages))
	}
	return report.Pages[0]
}

// 200 OK — страница помечена как ok.
func TestAnalyzeSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("<html><body>ok</body></html>"))
	}))
	defer srv.Close()

	data, err := crawler.Analyze(context.Background(), crawler.Options{
		URL:        srv.URL,
		HTTPClient: srv.Client(),
		IndentJSON: true,
	})
	if err != nil {
		t.Fatalf("Analyze() error: %v", err)
	}

	report := decodeReport(t, data)
	if report.RootURL != srv.URL {
		t.Errorf("root_url = %q, want %q", report.RootURL, srv.URL)
	}
	if report.GeneratedAt == "" {
		t.Error("generated_at is empty")
	}
	page := requireSinglePage(t, report)
	if page.URL != srv.URL {
		t.Errorf("page.url = %q, want %q", page.URL, srv.URL)
	}
	if page.BrokenLinks == nil {
		t.Error("broken_links is null, want empty array")
	}
	if page.HTTPStatus != http.StatusOK {
		t.Errorf("page.http_status = %d, want %d", page.HTTPStatus, http.StatusOK)
	}
	if page.Status != "ok" || page.Error != "" {
		t.Errorf("page.status = %q, page.error = %q, want ok and empty", page.Status, page.Error)
	}
}

// 404 — ответ есть, но это не успех.
func TestAnalyzeNotFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer srv.Close()

	data, err := crawler.Analyze(context.Background(), crawler.Options{
		URL:        srv.URL,
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("Analyze() error: %v", err)
	}

	page := requireSinglePage(t, decodeReport(t, data))
	if page.HTTPStatus != http.StatusNotFound {
		t.Errorf("page.http_status = %d, want %d", page.HTTPStatus, http.StatusNotFound)
	}
	if page.Status != "error" {
		t.Errorf("page.status = %q, want error", page.Status)
	}
	if page.Error == "" {
		t.Error("page.error is empty, want a message about unexpected status")
	}
}

// 500 — краулер повторяет запрос и в итоге пишет ошибку.
func TestAnalyzeServerErrorRetries(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	data, err := crawler.Analyze(context.Background(), crawler.Options{
		URL:        srv.URL,
		Retries:    2,
		Timeout:    50 * time.Millisecond,
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("Analyze() error: %v", err)
	}

	if got := calls.Load(); got != 3 {
		t.Errorf("requests made = %d, want 3 (initial request + 2 retries)", got)
	}
	page := requireSinglePage(t, decodeReport(t, data))
	if page.Status != "error" {
		t.Errorf("page.status = %q, want error after exhausting retries", page.Status)
	}
	if !strings.Contains(page.Error, "500") {
		t.Errorf("page.error = %q, want it to mention status 500", page.Error)
	}
}

// Сбой сети: клиент отдаёт ошибку вместо ответа.
// Ошибка идёт в отчёт, а не наружу из Analyze.
func TestAnalyzeNetworkError(t *testing.T) {
	client := fakeClient(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("connection refused")
	})

	data, err := crawler.Analyze(context.Background(), crawler.Options{
		URL:        "http://example.test",
		HTTPClient: client,
	})
	if err != nil {
		t.Fatalf("network error must be reported in the report, not returned as error: %v", err)
	}

	page := requireSinglePage(t, decodeReport(t, data))
	if page.Status != "error" {
		t.Errorf("page.status = %q, want error", page.Status)
	}
	if !strings.Contains(page.Error, "connection refused") {
		t.Errorf("page.error = %q, want it to contain the transport error", page.Error)
	}
}

// Таймаут: транспорт ждёт отмены контекста запроса — так изображаем зависание.
func TestAnalyzeTimeout(t *testing.T) {
	client := fakeClient(func(req *http.Request) (*http.Response, error) {
		<-req.Context().Done()
		return nil, req.Context().Err()
	})

	data, err := crawler.Analyze(context.Background(), crawler.Options{
		URL:        "http://example.test",
		Timeout:    50 * time.Millisecond,
		HTTPClient: client,
	})
	if err != nil {
		t.Fatalf("timeout must be reported in the report, not returned as error: %v", err)
	}

	page := requireSinglePage(t, decodeReport(t, data))
	if page.Status != "error" {
		t.Errorf("page.status = %q, want error", page.Status)
	}
	if page.Error == "" {
		t.Error("page.error is empty, want a timeout description")
	}
}

// Проверяем, что настройки попадают в запрос: User-Agent и Accept.
func TestAnalyzeSendsConfiguredHeaders(t *testing.T) {
	var gotUserAgent, gotAccept string
	client := fakeClient(func(req *http.Request) (*http.Response, error) {
		gotUserAgent = req.Header.Get("User-Agent")
		gotAccept = req.Header.Get("Accept")
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       http.NoBody,
		}, nil
	})

	if _, err := crawler.Analyze(context.Background(), crawler.Options{
		URL:        "http://example.test",
		UserAgent:  "custom-agent/1.0",
		HTTPClient: client,
	}); err != nil {
		t.Fatalf("Analyze() error: %v", err)
	}

	if gotUserAgent != "custom-agent/1.0" {
		t.Errorf("User-Agent = %q, want custom-agent/1.0", gotUserAgent)
	}
	if gotAccept == "" {
		t.Error("Accept header is empty, want it to be set")
	}
}

// Плохой URL — ошибка ещё до запросов.
func TestAnalyzeValidation(t *testing.T) {
	tests := []struct {
		name string
		url  string
	}{
		{name: "empty url", url: ""},
		{name: "relative url", url: "not-a-url"},
		{name: "unsupported scheme", url: "ftp://example.com"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := crawler.Analyze(context.Background(), crawler.Options{URL: tt.url}); err == nil {
				t.Errorf("Analyze(%q) error = nil, want validation error", tt.url)
			}
		})
	}
}

// На странице есть рабочая ссылка, битая (404), mailto, пустая и якорь.
// В отчёт должна попасть только битая.
func TestAnalyzeDetectsBrokenLinks(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			_, _ = w.Write([]byte(`<!doctype html><html><body>
				<a href="/good.html">good</a>
				<a href="/missing.css">missing</a>
				<a href="mailto:someone@example.com">mail</a>
				<a href="">empty</a>
				<a href="#top">anchor</a>
			</body></html>`))
		case "/good.html":
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	data, err := crawler.Analyze(context.Background(), crawler.Options{
		URL:        srv.URL,
		Depth:      1, // только стартовая страница
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("Analyze() error: %v", err)
	}

	page := requireSinglePage(t, decodeReport(t, data))
	if len(page.BrokenLinks) != 1 {
		t.Fatalf("broken_links = %+v, want exactly 1 broken link", page.BrokenLinks)
	}
	got := page.BrokenLinks[0]
	if got.URL != srv.URL+"/missing.css" {
		t.Errorf("broken url = %q, want %q", got.URL, srv.URL+"/missing.css")
	}
	if got.StatusCode != http.StatusNotFound {
		t.Errorf("status_code = %d, want %d", got.StatusCode, http.StatusNotFound)
	}
	if want := http.StatusText(http.StatusNotFound); got.Error != want {
		t.Errorf("error = %q, want %q", got.Error, want)
	}
}

// Ссылка на недоступный хост: ошибка сети идёт в Error, status_code пустой.
func TestAnalyzeBrokenLinkNetworkError(t *testing.T) {
	pageHTML := `<html><body><a href="http://cdn.example.test/app.js">script</a></body></html>`

	client := fakeClient(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == "cdn.example.test" {
			return nil, errors.New("dial tcp: lookup cdn.example.test: no such host")
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(pageHTML)),
		}, nil
	})

	data, err := crawler.Analyze(context.Background(), crawler.Options{
		URL:        "http://example.test",
		HTTPClient: client,
	})
	if err != nil {
		t.Fatalf("Analyze() error: %v", err)
	}

	page := requireSinglePage(t, decodeReport(t, data))
	if len(page.BrokenLinks) != 1 {
		t.Fatalf("broken_links = %+v, want exactly 1 broken link", page.BrokenLinks)
	}
	got := page.BrokenLinks[0]
	if got.URL != "http://cdn.example.test/app.js" {
		t.Errorf("broken url = %q, want cdn.example.test/app.js", got.URL)
	}
	if got.StatusCode != 0 {
		t.Errorf("status_code = %d, want 0 for network error", got.StatusCode)
	}
	if !strings.Contains(got.Error, "no such host") {
		t.Errorf("error = %q, want it to contain the network error", got.Error)
	}
}

// serveHTML поднимает тестовый сервер, который на всё отдаёт заданный HTML с 200.
// Сервер закроется сам после теста. Возвращает сервер и его URL.
func serveHTML(t *testing.T, html string) (*httptest.Server, string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, html)
	}))
	t.Cleanup(srv.Close)
	return srv, srv.URL
}

// Все три SEO-тега есть: флаги true, тексты без лишних пробелов.
func TestAnalyzeSEOAllTagsPresent(t *testing.T) {
	srv, url := serveHTML(t, `<html><head>
		<title>  Example   Test  </title>
		<meta name="description" content="Short   description">
	</head><body><h1>Hello</h1></body></html>`)

	data, err := crawler.Analyze(context.Background(), crawler.Options{
		URL:        url,
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("Analyze() error: %v", err)
	}

	got := requireSinglePage(t, decodeReport(t, data)).SEO
	if !got.HasTitle || got.Title != "Example Test" {
		t.Errorf("title = (%v, %q), want (true, %q)", got.HasTitle, got.Title, "Example Test")
	}
	if !got.HasDescription || got.Description != "Short description" {
		t.Errorf("description = (%v, %q), want (true, %q)", got.HasDescription, got.Description, "Short description")
	}
	if !got.HasH1 {
		t.Error("has_h1 = false, want true")
	}
}

// SEO-тегов нет: флаги false, строки пустые.
func TestAnalyzeSEOTagsMissing(t *testing.T) {
	srv, url := serveHTML(t, `<html><head></head><body><p>no seo here</p></body></html>`)

	data, err := crawler.Analyze(context.Background(), crawler.Options{
		URL:        url,
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("Analyze() error: %v", err)
	}

	got := requireSinglePage(t, decodeReport(t, data)).SEO
	if got.HasTitle || got.HasDescription || got.HasH1 {
		t.Errorf("flags = (%v, %v, %v), want all false", got.HasTitle, got.HasDescription, got.HasH1)
	}
	if got.Title != "" || got.Description != "" {
		t.Errorf("texts = (%q, %q), want both empty", got.Title, got.Description)
	}
}

// HTML-сущности раскодируются: & → &, &#38; → &, < → <.
func TestAnalyzeSEODecodesHTMLEntities(t *testing.T) {
	srv, url := serveHTML(t, `<html><head>
		<title>Fish & Chips &#38; More</title>
		<meta name="description" content="Tom & Jerry <3">
	</head><body><h1>A & B</h1></body></html>`)

	data, err := crawler.Analyze(context.Background(), crawler.Options{
		URL:        url,
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("Analyze() error: %v", err)
	}

	got := requireSinglePage(t, decodeReport(t, data)).SEO
	if got.Title != "Fish & Chips & More" {
		t.Errorf("title = %q, want %q", got.Title, "Fish & Chips & More")
	}
	if got.Description != "Tom & Jerry <3" {
		t.Errorf("description = %q, want %q", got.Description, "Tom & Jerry <3")
	}
	if !got.HasH1 {
		t.Error("has_h1 = false, want true")
	}
}

// htmlResponse делает http.Response с HTML-телом и заданным статусом.
// Content-Length выставляем по телу, как это сделал бы настоящий сервер.
func htmlResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode:    status,
		Header:        http.Header{"Content-Type": []string{"text/html; charset=utf-8"}},
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
	}
}

// assetResponse — ответ ассета с явным Content-Length. -1 значит, что заголовка нет.
func assetResponse(status int, body string, contentLength int64) *http.Response {
	return &http.Response{
		StatusCode:    status,
		Header:        http.Header{"Content-Type": []string{"application/octet-stream"}},
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: contentLength,
	}
}

// pageURLSet собирает URL страниц в множество.
func pageURLSet(pages []crawler.PageResult) map[string]struct{} {
	set := make(map[string]struct{}, len(pages))
	for _, p := range pages {
		set[p.URL] = struct{}{}
	}
	return set
}

// Глубина задаёт число уровней: стартовая — depth 0, её ссылки — depth 1.
// Поэтому Depth = 1 берёт только стартовую страницу.
func TestAnalyzeRespectsDepthLimit(t *testing.T) {
	site := map[string]string{
		"http://site.test/":  `<a href="/a">a</a><a href="/b">b</a>`,
		"http://site.test/a": `<a href="/c">c</a>`,
		"http://site.test/b": `leaf`,
		"http://site.test/c": `leaf`,
	}
	client := fakeClient(func(req *http.Request) (*http.Response, error) {
		body, ok := site[req.URL.String()]
		if !ok {
			return htmlResponse(http.StatusNotFound, ""), nil
		}
		return htmlResponse(http.StatusOK, body), nil
	})

	tests := []struct {
		depth int
		want  []string
	}{
		{depth: 1, want: []string{"http://site.test/"}},
		{depth: 2, want: []string{"http://site.test/", "http://site.test/a", "http://site.test/b"}},
		{depth: 3, want: []string{"http://site.test/", "http://site.test/a", "http://site.test/b", "http://site.test/c"}},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("depth=%d", tt.depth), func(t *testing.T) {
			data, err := crawler.Analyze(context.Background(), crawler.Options{
				URL:        "http://site.test/",
				Depth:      tt.depth,
				HTTPClient: client,
			})
			if err != nil {
				t.Fatalf("Analyze() error: %v", err)
			}
			got := pageURLSet(decodeReport(t, data).Pages)
			if len(got) != len(tt.want) {
				t.Fatalf("pages = %v, want %v", got, tt.want)
			}
			for _, url := range tt.want {
				if _, ok := got[url]; !ok {
					t.Errorf("missing page %q in %v", url, got)
				}
			}
		})
	}
}

// Поле depth в отчёте — это расстояние от стартовой страницы.
func TestAnalyzeReportsPageDepth(t *testing.T) {
	client := fakeClient(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/":
			return htmlResponse(http.StatusOK, `<a href="/a">a</a>`), nil
		case "/a":
			return htmlResponse(http.StatusOK, `<a href="/b">b</a>`), nil
		default:
			return htmlResponse(http.StatusOK, "ok"), nil
		}
	})

	data, err := crawler.Analyze(context.Background(), crawler.Options{
		URL:        "http://site.test/",
		Depth:      3,
		HTTPClient: client,
	})
	if err != nil {
		t.Fatalf("Analyze() error: %v", err)
	}

	want := map[string]int{
		"http://site.test/":  0,
		"http://site.test/a": 1,
		"http://site.test/b": 2,
	}
	pages := decodeReport(t, data).Pages
	if len(pages) != len(want) {
		t.Fatalf("len(pages) = %d, want %d", len(pages), len(want))
	}
	for _, p := range pages {
		w, ok := want[p.URL]
		if !ok {
			t.Errorf("unexpected page %q", p.URL)
			continue
		}
		if p.Depth != w {
			t.Errorf("page %q depth = %d, want %d", p.URL, p.Depth, w)
		}
	}
}

// Внешние домены как страницы не обходим, но ссылки проверяем.
// В pages только страницы своего домена.
func TestAnalyzeSkipsExternalDomain(t *testing.T) {
	client := fakeClient(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Hostname() {
		case "site.test":
			if req.URL.Path == "/" {
				return htmlResponse(http.StatusOK,
					`<a href="/one">1</a><a href="/two">2</a><a href="http://external.test/x">ext</a>`), nil
			}
			return htmlResponse(http.StatusOK, "ok"), nil
		case "external.test":
			return htmlResponse(http.StatusOK, "external"), nil
		}
		return htmlResponse(http.StatusNotFound, ""), nil
	})

	data, err := crawler.Analyze(context.Background(), crawler.Options{
		URL:        "http://site.test/",
		Depth:      3,
		HTTPClient: client,
	})
	if err != nil {
		t.Fatalf("Analyze() error: %v", err)
	}

	report := decodeReport(t, data)
	got := pageURLSet(report.Pages)
	if len(report.Pages) != 3 {
		t.Fatalf("len(pages) = %d (%v), want 3 internal pages", len(report.Pages), got)
	}
	for _, url := range []string{"http://site.test/", "http://site.test/one", "http://site.test/two"} {
		if _, ok := got[url]; !ok {
			t.Errorf("missing internal page %q", url)
		}
	}
	if _, ok := got["http://external.test/x"]; ok {
		t.Error("external page must not be crawled into pages")
	}
}

// Одинаковые ссылки в HTML не дают повторов страницы в отчёте.
func TestAnalyzeDeduplicatesPages(t *testing.T) {
	client := fakeClient(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/" {
			return htmlResponse(http.StatusOK,
				`<a href="/dup">1</a><a href="/dup">2</a><a href="/dup">3</a>`), nil
		}
		return htmlResponse(http.StatusOK, "ok"), nil
	})

	data, err := crawler.Analyze(context.Background(), crawler.Options{
		URL:        "http://site.test/",
		Depth:      2,
		HTTPClient: client,
	})
	if err != nil {
		t.Fatalf("Analyze() error: %v", err)
	}

	count := 0
	for _, p := range decodeReport(t, data).Pages {
		if p.URL == "http://site.test/dup" {
			count++
		}
	}
	if count != 1 {
		t.Errorf("page /dup appears %d times, want 1", count)
	}
}

// Отмена контекста: Analyze не падает и отдаёт валидный JSON с тем, что собрал.
func TestAnalyzeCancellationReturnsPartialReport(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var once sync.Once
	client := fakeClient(func(req *http.Request) (*http.Response, error) {
		once.Do(cancel)
		if req.URL.Path == "/" {
			return htmlResponse(http.StatusOK, `<a href="/next">n</a>`), nil
		}
		return htmlResponse(http.StatusOK, "ok"), nil
	})

	data, err := crawler.Analyze(ctx, crawler.Options{
		URL:        "http://site.test/",
		Depth:      3,
		HTTPClient: client,
	})
	if err != nil {
		t.Fatalf("Analyze() must not fail on cancellation: %v", err)
	}

	report := decodeReport(t, data) // упадёт, если JSON битый
	if len(report.Pages) != 1 {
		t.Fatalf("len(pages) = %d, want 1 (start page collected before cancel)", len(report.Pages))
	}
	if report.Pages[0].URL != "http://site.test/" {
		t.Errorf("page url = %q, want start page", report.Pages[0].URL)
	}
}

// Задержка не меняет отчёт: страницы и статусы те же, что и без задержки.
func TestAnalyzeThrottlingKeepsReportConsistent(t *testing.T) {
	site := map[string]string{
		"http://site.test/":  `<a href="/a">a</a>`,
		"http://site.test/a": `<a href="/b">b</a>`,
		"http://site.test/b": `leaf`,
	}
	client := fakeClient(func(req *http.Request) (*http.Response, error) {
		body, ok := site[req.URL.String()]
		if !ok {
			return htmlResponse(http.StatusNotFound, ""), nil
		}
		return htmlResponse(http.StatusOK, body), nil
	})

	run := func(delay time.Duration) crawler.Report {
		data, err := crawler.Analyze(context.Background(), crawler.Options{
			URL:        "http://site.test/",
			Depth:      4,
			Delay:      delay,
			HTTPClient: client,
		})
		if err != nil {
			t.Fatalf("Analyze(delay=%v) error: %v", delay, err)
		}
		return decodeReport(t, data)
	}

	limited := run(5 * time.Millisecond)
	unlimited := run(0)

	if len(limited.Pages) != len(unlimited.Pages) {
		t.Fatalf("limited pages = %d, unlimited pages = %d", len(limited.Pages), len(unlimited.Pages))
	}
	limitedURLs := pageURLSet(limited.Pages)
	unlimitedURLs := pageURLSet(unlimited.Pages)
	if len(limitedURLs) != len(unlimitedURLs) {
		t.Fatalf("page sets differ: %v vs %v", limitedURLs, unlimitedURLs)
	}
	for url := range unlimitedURLs {
		if _, ok := limitedURLs[url]; !ok {
			t.Errorf("limited run missing page %q", url)
		}
	}
	for _, p := range limited.Pages {
		if p.Status != "ok" {
			t.Errorf("page %q status = %q, want ok (no timeouts under throttle)", p.URL, p.Status)
		}
	}
}

// С задержкой соседние запросы (и проверка ссылок тоже) идут не чаще заданного.
// Часы настоящие, поэтому проверяем с небольшим допуском.
func TestAnalyzeDelaySpacesHTTPRequests(t *testing.T) {
	var (
		mu    sync.Mutex
		times []time.Time
	)
	client := fakeClient(func(req *http.Request) (*http.Response, error) {
		mu.Lock()
		times = append(times, time.Now())
		mu.Unlock()
		switch req.URL.Path {
		case "/":
			return htmlResponse(http.StatusOK, `<a href="/a">a</a>`), nil
		case "/a":
			return htmlResponse(http.StatusOK, `<a href="/b">b</a>`), nil
		default:
			return htmlResponse(http.StatusOK, "leaf"), nil
		}
	})

	const (
		delay     = 15 * time.Millisecond
		tolerance = 5 * time.Millisecond
	)
	if _, err := crawler.Analyze(context.Background(), crawler.Options{
		URL:        "http://site.test/",
		Depth:      4,
		Delay:      delay,
		HTTPClient: client,
	}); err != nil {
		t.Fatalf("Analyze() error: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(times) < 4 {
		t.Fatalf("requests = %d, want >= 4", len(times))
	}
	for i := 1; i < len(times); i++ {
		if gap := times[i].Sub(times[i-1]); gap < delay-tolerance {
			t.Errorf("gap[%d] = %v, want >= %v", i, gap, delay)
		}
	}
}

// sequenceClient отдаёт заданную последовательность статусов: i-й запрос —
// statuses[i], дальше повторяется последний. Статус 0 — сбой сети.
// Возвращает клиент и счётчик запросов.
func sequenceClient(statuses []int) (*http.Client, *int32) {
	var calls int32
	client := fakeClient(func(*http.Request) (*http.Response, error) {
		i := int(atomic.AddInt32(&calls, 1)) - 1
		if i >= len(statuses) {
			i = len(statuses) - 1
		}
		if statuses[i] == 0 {
			return nil, errors.New("connection reset by peer")
		}
		return htmlResponse(statuses[i], ""), nil
	})
	return client, &calls
}

// Повторы кончились — в отчёте ошибка, а запросов было retries + 1.
func TestAnalyzeRetriesUntilExhausted(t *testing.T) {
	client, calls := sequenceClient([]int{500, 500, 500})

	data, err := crawler.Analyze(context.Background(), crawler.Options{
		URL:          "http://site.test/",
		Retries:      2,
		RetryBackoff: time.Millisecond,
		HTTPClient:   client,
	})
	if err != nil {
		t.Fatalf("Analyze() error: %v", err)
	}

	page := requireSinglePage(t, decodeReport(t, data))
	if page.Status != "error" {
		t.Errorf("page.status = %q, want error after exhausting retries", page.Status)
	}
	if got := atomic.LoadInt32(calls); got != 3 {
		t.Errorf("requests = %d, want 3 (retries + 1)", got)
	}
}

// Первая попытка упала, вторая прошла — итог успешный.
func TestAnalyzeRetrySucceedsOnSecondAttempt(t *testing.T) {
	client, calls := sequenceClient([]int{500, 200})

	data, err := crawler.Analyze(context.Background(), crawler.Options{
		URL:          "http://site.test/",
		Retries:      2,
		RetryBackoff: time.Millisecond,
		HTTPClient:   client,
	})
	if err != nil {
		t.Fatalf("Analyze() error: %v", err)
	}

	page := requireSinglePage(t, decodeReport(t, data))
	if page.Status != "ok" || page.HTTPStatus != http.StatusOK {
		t.Errorf("page = (%q, %d), want ok/200", page.Status, page.HTTPStatus)
	}
	if got := atomic.LoadInt32(calls); got != 2 {
		t.Errorf("requests = %d, want 2 (initial + one retry)", got)
	}
}

// 404 не повторяем.
func TestAnalyzeDoesNotRetryClientErrors(t *testing.T) {
	client, calls := sequenceClient([]int{http.StatusNotFound})

	data, err := crawler.Analyze(context.Background(), crawler.Options{
		URL:          "http://site.test/",
		Retries:      3,
		RetryBackoff: time.Millisecond,
		HTTPClient:   client,
	})
	if err != nil {
		t.Fatalf("Analyze() error: %v", err)
	}

	page := requireSinglePage(t, decodeReport(t, data))
	if page.Status != "error" {
		t.Errorf("page.status = %q, want error", page.Status)
	}
	if got := atomic.LoadInt32(calls); got != 1 {
		t.Errorf("requests = %d, want 1 (404 must not be retried)", got)
	}
}

// 429 — временная ошибка, повторяем.
func TestAnalyzeRetriesOnTooManyRequests(t *testing.T) {
	client, calls := sequenceClient([]int{http.StatusTooManyRequests, http.StatusOK})

	data, err := crawler.Analyze(context.Background(), crawler.Options{
		URL:          "http://site.test/",
		Retries:      2,
		RetryBackoff: time.Millisecond,
		HTTPClient:   client,
	})
	if err != nil {
		t.Fatalf("Analyze() error: %v", err)
	}

	page := requireSinglePage(t, decodeReport(t, data))
	if page.Status != "ok" {
		t.Errorf("page.status = %q, want ok after 429 then 200", page.Status)
	}
	if got := atomic.LoadInt32(calls); got != 2 {
		t.Errorf("requests = %d, want 2", got)
	}
}

// Сбой сети — временная ошибка, повторяем.
func TestAnalyzeRetriesOnNetworkError(t *testing.T) {
	client, calls := sequenceClient([]int{0, http.StatusOK})

	data, err := crawler.Analyze(context.Background(), crawler.Options{
		URL:          "http://site.test/",
		Retries:      2,
		RetryBackoff: time.Millisecond,
		HTTPClient:   client,
	})
	if err != nil {
		t.Fatalf("Analyze() error: %v", err)
	}

	page := requireSinglePage(t, decodeReport(t, data))
	if page.Status != "ok" {
		t.Errorf("page.status = %q, want ok after network error then success", page.Status)
	}
	if got := atomic.LoadInt32(calls); got != 2 {
		t.Errorf("requests = %d, want 2", got)
	}
}

// Пауза между попытками не ноль: две паузы дают заметную задержку.
func TestAnalyzeRetryBackoffIsNonZero(t *testing.T) {
	const backoff = 30 * time.Millisecond
	client, _ := sequenceClient([]int{500, 500, http.StatusOK})

	start := time.Now()
	data, err := crawler.Analyze(context.Background(), crawler.Options{
		URL:          "http://site.test/",
		Retries:      2,
		RetryBackoff: backoff,
		HTTPClient:   client,
	})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Analyze() error: %v", err)
	}

	if page := requireSinglePage(t, decodeReport(t, data)); page.Status != "ok" {
		t.Errorf("page.status = %q, want ok", page.Status)
	}
	if elapsed < 2*backoff {
		t.Errorf("elapsed = %v, want >= %v (two non-zero backoffs)", elapsed, 2*backoff)
	}
}

// Отмена контекста сразу прекращает повторы.
func TestAnalyzeCancellationStopsRetries(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var calls int32
	client := fakeClient(func(*http.Request) (*http.Response, error) {
		if atomic.AddInt32(&calls, 1) == 1 {
			cancel() // отменяем во время первой попытки
			return htmlResponse(http.StatusInternalServerError, ""), nil
		}
		return htmlResponse(http.StatusOK, ""), nil
	})

	data, err := crawler.Analyze(ctx, crawler.Options{
		URL:          "http://site.test/",
		Retries:      5,
		RetryBackoff: time.Hour, // если бы повторы шли, тест завис бы
		HTTPClient:   client,
	})
	if err != nil {
		t.Fatalf("Analyze() must not fail on cancellation: %v", err)
	}

	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Errorf("requests = %d, want 1 (retries stopped by cancellation)", got)
	}
	_ = decodeReport(t, data) // упадёт, если JSON битый
}

// В битых ссылках виден результат последней попытки.
func TestAnalyzeBrokenLinkUsesLastAttempt(t *testing.T) {
	var calls int32
	client := fakeClient(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/" {
			return htmlResponse(http.StatusOK, `<a href="/flaky">x</a>`), nil
		}
		atomic.AddInt32(&calls, 1)
		return htmlResponse(http.StatusInternalServerError, ""), nil
	})

	data, err := crawler.Analyze(context.Background(), crawler.Options{
		URL:          "http://site.test/",
		Depth:        1,
		Retries:      2,
		RetryBackoff: time.Millisecond,
		HTTPClient:   client,
	})
	if err != nil {
		t.Fatalf("Analyze() error: %v", err)
	}

	page := requireSinglePage(t, decodeReport(t, data))
	if len(page.BrokenLinks) != 1 {
		t.Fatalf("broken_links = %+v, want exactly 1", page.BrokenLinks)
	}
	bl := page.BrokenLinks[0]
	if bl.URL != "http://site.test/flaky" {
		t.Errorf("broken url = %q, want %q", bl.URL, "http://site.test/flaky")
	}
	if !strings.Contains(bl.Error, "500") {
		t.Errorf("broken link error = %q, want it to mention the last status 500", bl.Error)
	}
	if got := atomic.LoadInt32(&calls); got != 3 {
		t.Errorf("flaky requests = %d, want 3 (retries + 1)", got)
	}
}

// Ассеты страницы попадают в отчёт с видом, кодом и размером.
func TestAnalyzeReportsAssets(t *testing.T) {
	const pageHTML = `<html><head>
		<link rel="stylesheet" href="/style.css">
	</head><body>
		<img src="/logo.png">
		<script src="/app.js"></script>
	</body></html>`
	client := fakeClient(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/":
			return htmlResponse(http.StatusOK, pageHTML), nil
		case "/style.css":
			return assetResponse(http.StatusOK, "", 300), nil
		case "/logo.png":
			return assetResponse(http.StatusOK, "", 12345), nil
		case "/app.js":
			return assetResponse(http.StatusOK, "", 2048), nil
		}
		return htmlResponse(http.StatusNotFound, ""), nil
	})

	data, err := crawler.Analyze(context.Background(), crawler.Options{
		URL:        "http://site.test/",
		Depth:      1,
		HTTPClient: client,
	})
	if err != nil {
		t.Fatalf("Analyze() error: %v", err)
	}

	page := requireSinglePage(t, decodeReport(t, data))
	got := make(map[string]crawler.Asset, len(page.Assets))
	for _, a := range page.Assets {
		got[a.URL] = a
	}
	want := map[string]struct {
		kind string
		size int64
	}{
		"http://site.test/style.css": {"style", 300},
		"http://site.test/logo.png":  {"image", 12345},
		"http://site.test/app.js":    {"script", 2048},
	}
	if len(got) != len(want) {
		t.Fatalf("assets = %v, want %d", got, len(want))
	}
	for url, w := range want {
		a, ok := got[url]
		if !ok {
			t.Errorf("missing asset %q", url)
			continue
		}
		if a.Type != w.kind {
			t.Errorf("asset %q type = %q, want %q", url, a.Type, w.kind)
		}
		if a.SizeBytes != w.size {
			t.Errorf("asset %q size = %d, want %d", url, a.SizeBytes, w.size)
		}
		if a.StatusCode != http.StatusOK || a.Error != "" {
			t.Errorf("asset %q = (status %d, error %q), want (200, \"\")", url, a.StatusCode, a.Error)
		}
	}
}

// Без Content-Length размер считаем по телу ответа.
func TestAnalyzeAssetWithoutContentLength(t *testing.T) {
	const body = "0123456789"
	client := fakeClient(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/" {
			return htmlResponse(http.StatusOK, `<img src="/pic.png">`), nil
		}
		return assetResponse(http.StatusOK, body, -1), nil
	})

	data, err := crawler.Analyze(context.Background(), crawler.Options{
		URL:        "http://site.test/",
		Depth:      1,
		HTTPClient: client,
	})
	if err != nil {
		t.Fatalf("Analyze() error: %v", err)
	}

	page := requireSinglePage(t, decodeReport(t, data))
	if len(page.Assets) != 1 {
		t.Fatalf("assets = %+v, want exactly 1", page.Assets)
	}
	a := page.Assets[0]
	if a.SizeBytes != int64(len(body)) {
		t.Errorf("size_bytes = %d, want %d", a.SizeBytes, len(body))
	}
	if a.Error != "" {
		t.Errorf("error = %q, want empty", a.Error)
	}
}

// Ответ ≥ 400: ассет в отчёте с кодом и сообщением, все поля JSON на месте.
func TestAnalyzeAssetErrorStatus(t *testing.T) {
	client := fakeClient(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/" {
			return htmlResponse(http.StatusOK, `<img src="/gone.png">`), nil
		}
		return htmlResponse(http.StatusNotFound, ""), nil
	})

	data, err := crawler.Analyze(context.Background(), crawler.Options{
		URL:        "http://site.test/",
		Depth:      1,
		HTTPClient: client,
	})
	if err != nil {
		t.Fatalf("Analyze() error: %v", err)
	}

	page := requireSinglePage(t, decodeReport(t, data))
	if len(page.Assets) != 1 {
		t.Fatalf("assets = %+v, want exactly 1", page.Assets)
	}
	a := page.Assets[0]
	if a.StatusCode != http.StatusNotFound {
		t.Errorf("status_code = %d, want %d", a.StatusCode, http.StatusNotFound)
	}
	if a.Error == "" {
		t.Error("error is empty, want a message for status >= 400")
	}

	// В JSON все поля ассета должны быть на месте даже при ошибке.
	var raw struct {
		Pages []struct {
			Assets []map[string]any `json:"assets"`
		} `json:"pages"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("unmarshal raw: %v", err)
	}
	if len(raw.Pages) == 0 || len(raw.Pages[0].Assets) == 0 {
		t.Fatal("no assets in raw JSON")
	}
	for _, key := range []string{"url", "type", "status_code", "size_bytes", "error"} {
		if _, ok := raw.Pages[0].Assets[0][key]; !ok {
			t.Errorf("asset JSON missing key %q", key)
		}
	}
}

// Один и тот же ассет на двух страницах качается один раз, данные совпадают.
func TestAnalyzeAssetFetchedOnce(t *testing.T) {
	var calls int32
	client := fakeClient(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/":
			return htmlResponse(http.StatusOK, `<a href="/a">a</a><img src="/shared.png">`), nil
		case "/a":
			return htmlResponse(http.StatusOK, `<img src="/shared.png">`), nil
		case "/shared.png":
			atomic.AddInt32(&calls, 1)
			return assetResponse(http.StatusOK, "", 100), nil
		}
		return htmlResponse(http.StatusNotFound, ""), nil
	})

	data, err := crawler.Analyze(context.Background(), crawler.Options{
		URL:        "http://site.test/",
		Depth:      3,
		HTTPClient: client,
	})
	if err != nil {
		t.Fatalf("Analyze() error: %v", err)
	}

	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Errorf("shared asset fetched %d times, want 1", got)
	}

	var seen []crawler.Asset
	for _, p := range decodeReport(t, data).Pages {
		for _, a := range p.Assets {
			if a.URL == "http://site.test/shared.png" {
				seen = append(seen, a)
			}
		}
	}
	if len(seen) != 2 {
		t.Fatalf("shared asset appears %d times, want 2", len(seen))
	}
	if seen[0] != seen[1] {
		t.Errorf("asset data differs: %+v vs %+v", seen[0], seen[1])
	}
}

// Сбой сети при загрузке ассета: размер 0, код 0, ошибка заполнена.
func TestAnalyzeAssetNetworkError(t *testing.T) {
	client := fakeClient(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/" {
			return htmlResponse(http.StatusOK, `<script src="http://cdn.test/app.js"></script>`), nil
		}
		return nil, errors.New("dial tcp: lookup cdn.test: no such host")
	})

	data, err := crawler.Analyze(context.Background(), crawler.Options{
		URL:        "http://site.test/",
		Depth:      1,
		HTTPClient: client,
	})
	if err != nil {
		t.Fatalf("Analyze() error: %v", err)
	}

	page := requireSinglePage(t, decodeReport(t, data))
	if len(page.Assets) != 1 {
		t.Fatalf("assets = %+v, want exactly 1", page.Assets)
	}
	a := page.Assets[0]
	if a.Type != "script" {
		t.Errorf("type = %q, want script", a.Type)
	}
	if a.StatusCode != 0 || a.SizeBytes != 0 {
		t.Errorf("asset = (status %d, size %d), want (0, 0)", a.StatusCode, a.SizeBytes)
	}
	if !strings.Contains(a.Error, "no such host") {
		t.Errorf("error = %q, want it to contain the network error", a.Error)
	}
}

// timestampRe находит значения временных полей, чтобы заменить их в тестах.
var timestampRe = regexp.MustCompile(`"(generated_at|discovered_at)":\s*"[^"]*"`)

// normalizeTimestamps подставляет фиксированное время вместо динамического.
func normalizeTimestamps(data []byte) []byte {
	return timestampRe.ReplaceAll(data, []byte(`"${1}": "2024-06-01T12:34:56Z"`))
}

// referenceJSON — эталон отчёта из задания (IndentJSON = true).
const referenceJSON = "{\n" +
	"  \"root_url\": \"https://example.com\",\n" +
	"  \"depth\": 1,\n" +
	"  \"generated_at\": \"2024-06-01T12:34:56Z\",\n" +
	"  \"pages\": [\n" +
	"    {\n" +
	"      \"url\": \"https://example.com\",\n" +
	"      \"depth\": 0,\n" +
	"      \"http_status\": 200,\n" +
	"      \"status\": \"ok\",\n" +
	"      \"error\": \"\",\n" +
	"      \"seo\": {\n" +
	"        \"has_title\": true,\n" +
	"        \"title\": \"Example title\",\n" +
	"        \"has_description\": true,\n" +
	"        \"description\": \"Example description\",\n" +
	"        \"has_h1\": true\n" +
	"      },\n" +
	"      \"broken_links\": [\n" +
	"        {\n" +
	"          \"url\": \"https://example.com/missing\",\n" +
	"          \"status_code\": 404,\n" +
	"          \"error\": \"Not Found\"\n" +
	"        }\n" +
	"      ],\n" +
	"      \"assets\": [\n" +
	"        {\n" +
	"          \"url\": \"https://example.com/static/logo.png\",\n" +
	"          \"type\": \"image\",\n" +
	"          \"status_code\": 200,\n" +
	"          \"size_bytes\": 12345,\n" +
	"          \"error\": \"\"\n" +
	"        }\n" +
	"      ],\n" +
	"      \"discovered_at\": \"2024-06-01T12:34:56Z\"\n" +
	"    }\n" +
	"  ]\n" +
	"}"

// referenceClient отдаёт страницы для эталонного сценария.
func referenceClient() *http.Client {
	const pageHTML = `<html><head>
		<title>Example title</title>
		<meta name="description" content="Example description">
	</head><body>
		<h1>Hello</h1>
		<a href="/missing">missing</a>
		<img src="/static/logo.png">
	</body></html>`
	return fakeClient(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "", "/":
			return htmlResponse(http.StatusOK, pageHTML), nil
		case "/static/logo.png":
			return assetResponse(http.StatusOK, "", 12345), nil
		}
		return htmlResponse(http.StatusNotFound, ""), nil
	})
}

// Отчёт совпадает с эталоном из задания (время нормализовано).
func TestAnalyzeMatchesReferenceJSON(t *testing.T) {
	data, err := crawler.Analyze(context.Background(), crawler.Options{
		URL:        "https://example.com",
		Depth:      1,
		IndentJSON: true,
		HTTPClient: referenceClient(),
	})
	if err != nil {
		t.Fatalf("Analyze() error: %v", err)
	}

	// Эталон разбираем и сериализуем заново: сравниваем содержимое и порядок
	// ключей, а не отступы в исходном литерале.
	var want crawler.Report
	if err := json.Unmarshal([]byte(referenceJSON), &want); err != nil {
		t.Fatalf("reference JSON is invalid: %v", err)
	}
	wantBytes, err := json.MarshalIndent(want, "", "  ")
	if err != nil {
		t.Fatalf("marshal reference: %v", err)
	}

	if got := normalizeTimestamps(data); string(got) != string(wantBytes) {
		t.Errorf("report JSON mismatch:\n--- got ---\n%s\n--- want ---\n%s", got, wantBytes)
	}
}

// clearTimestamps убирает динамические поля перед сравнением.
func clearTimestamps(r *crawler.Report) {
	r.GeneratedAt = ""
	for i := range r.Pages {
		r.Pages[i].DiscoveredAt = ""
	}
}

// IndentJSON меняет только форматирование, содержимое и порядок ключей те же.
func TestAnalyzeIndentJSONKeepsContent(t *testing.T) {
	run := func(indent bool) []byte {
		data, err := crawler.Analyze(context.Background(), crawler.Options{
			URL:        "https://example.com",
			Depth:      1,
			IndentJSON: indent,
			HTTPClient: referenceClient(),
		})
		if err != nil {
			t.Fatalf("Analyze(indent=%v) error: %v", indent, err)
		}
		return data
	}

	compact := run(false)
	indented := run(true)

	if strings.Contains(string(compact), "\n") {
		t.Error("compact JSON must not contain newlines")
	}
	if !strings.Contains(string(indented), "\n") {
		t.Error("indented JSON must contain newlines")
	}

	var c, i crawler.Report
	if err := json.Unmarshal(compact, &c); err != nil {
		t.Fatalf("unmarshal compact: %v", err)
	}
	if err := json.Unmarshal(indented, &i); err != nil {
		t.Fatalf("unmarshal indented: %v", err)
	}
	clearTimestamps(&c)
	clearTimestamps(&i)
	if !reflect.DeepEqual(c, i) {
		t.Errorf("content differs:\ncompact:  %+v\nindented: %+v", c, i)
	}
}
