package crawler_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"code/code/crawler"
)

// roundTripFunc — адаптер, позволяющий заменить транспорт http.Client обычной
// функцией. Благодаря ему HTTP-логику краулера можно тестировать без реальных
// сетевых вызовов: клиент передаётся в Analyze через Options.HTTPClient.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

// fakeClient собирает http.Client с подменённым транспортом.
func fakeClient(fn roundTripFunc) *http.Client {
	return &http.Client{Transport: fn}
}

// decodeReport разбирает JSON-отчёт, возвращённый Analyze.
func decodeReport(t *testing.T, data []byte) crawler.Report {
	t.Helper()
	var report crawler.Report
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatalf("unmarshal report: %v", err)
	}
	return report
}

// requireSinglePage проверяет, что в отчёте ровно одна страница, и возвращает её.
func requireSinglePage(t *testing.T, report crawler.Report) crawler.PageResult {
	t.Helper()
	if len(report.Pages) != 1 {
		t.Fatalf("len(pages) = %d, want 1", len(report.Pages))
	}
	return report.Pages[0]
}

// Успешный ответ 200 OK: краулер помечает страницу как ok.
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

// Невалидный статус 404: ответ получен, но это не успех.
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

// Серверная ошибка 500: краулер делает повторные попытки и сообщает об ошибке.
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

// Сетевой сбой: транспорт клиента возвращает ошибку вместо ответа.
// Ошибка должна попасть в отчёт, а не быть возвращена как ошибка Analyze.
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

// Таймаут: транспорт ждёт отмены контекста запроса, что имитирует зависание.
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

// Проверяем, что опции прокидываются в HTTP-запрос: User-Agent и Accept.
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

// Валидация входа: некорректный URL возвращает ошибку до любых запросов.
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
// В отчёте должна остаться только битая — остальное либо доступно, либо игнорируется.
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
		Depth:      1, // только стартовая страница: проверяем битые ссылки на ней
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
	if got.Error != "" {
		t.Errorf("error = %q, want empty for http failure", got.Error)
	}
}

// Ссылка на недоступный хост: сетевая ошибка попадает в поле Error,
// поле status_code остаётся пустым. Тест не зависит от метода запроса.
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

// serveHTML поднимает тестовый сервер, который на любой запрос отдаёт
// переданный HTML с кодом 200. Сервер автоматически закрывается по завершении
// теста. Возвращает сам сервер и его URL.
func serveHTML(t *testing.T, html string) (*httptest.Server, string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, html)
	}))
	t.Cleanup(srv.Close)
	return srv, srv.URL
}

// Все три SEO-тега присутствуют: флаги true, тексты очищены от лишних пробелов.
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

// Ни один из SEO-тегов не задан: флаги false, соответствующие строки пустые.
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

// HTML-сущности в тегах раскодируются в человекочитаемый текст:
// & → &, &#38; → &, < → <.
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

// htmlResponse собирает http.Response с HTML-телом и заданным статусом.
func htmlResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"text/html; charset=utf-8"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

// pageURLSet возвращает множество URL страниц отчёта.
func pageURLSet(pages []crawler.PageResult) map[string]struct{} {
	set := make(map[string]struct{}, len(pages))
	for _, p := range pages {
		set[p.URL] = struct{}{}
	}
	return set
}

// Глубина обхода ограничивает число уровней: стартовая страница — depth 0, её
// прямые ссылки — depth 1 и так далее. Параметр Depth задаёт число уровней,
// поэтому Depth = 1 обходит только стартовую страницу.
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

// Поле depth в записи страницы отражает расстояние от стартового URL.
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

// Ссылки на внешние домены не обходятся как страницы, но проверяются на
// доступность. В pages попадают только страницы исходного домена.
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

// Дубликаты ссылок в исходном HTML не приводят к повторным записям страницы.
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

// При отмене контекста Analyze не возвращает ошибку и отдаёт валидный JSON с уже
// собранными страницами.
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

	report := decodeReport(t, data) // ошибка разбора означала бы невалидный JSON
	if len(report.Pages) != 1 {
		t.Fatalf("len(pages) = %d, want 1 (start page collected before cancel)", len(report.Pages))
	}
	if report.Pages[0].URL != "http://site.test/" {
		t.Errorf("page url = %q, want start page", report.Pages[0].URL)
	}
}

// Ограничение скорости не меняет содержимое отчёта: набор страниц и их статусы
// совпадают при обходе с задержкой и без неё, таймаутов не возникает.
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

// С настроенной задержкой соседние HTTP-запросы (включая проверку ссылок)
// разделены интервалом не меньше заданного. Тест использует реальные часы,
// поэтому проверяется с небольшим допуском.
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
