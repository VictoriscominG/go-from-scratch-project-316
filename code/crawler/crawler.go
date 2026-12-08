package crawler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	neturl "net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/html"
)

const (
	defaultDepth       = 10
	defaultRetries     = 1
	defaultTimeout     = 15 * time.Second
	defaultConcurrency = 4
	defaultUserAgent   = "hexlet-go-crawler"
	maxBodySize        = 10 << 20
)

type Options struct {
	URL         string
	Depth       int
	Retries     int
	Delay       time.Duration
	Timeout     time.Duration
	RPS         int
	UserAgent   string
	Concurrency int
	IndentJSON  bool
	HTTPClient  *http.Client
}

// PageResult — результат обработки одной страницы.
type PageResult struct {
	URL          string       `json:"url"`
	Depth        int          `json:"depth"`
	HTTPStatus   int          `json:"http_status"`
	Status       string       `json:"status"`
	SEO          SEO          `json:"seo"`
	Error        string       `json:"error,omitempty"`
	BrokenLinks  []BrokenLink `json:"broken_links"`
	DiscoveredAt string       `json:"discovered_at"`
}

// BrokenLink — ссылка на странице, целевой ресурс которой недоступен:
// HTTP 4xx/5xx (заполнен StatusCode) или сетевая ошибка (заполнен Error).
type BrokenLink struct {
	URL        string `json:"url"`
	StatusCode int    `json:"status_code,omitempty"`
	Error      string `json:"error,omitempty"`
}

// Report — черновой JSON-отчёт по обходу.
type Report struct {
	RootURL     string       `json:"root_url"`
	Depth       int          `json:"depth"`
	GeneratedAt string       `json:"generated_at"`
	Pages       []PageResult `json:"pages"`
}

// limiter ограничивает скорость запросов: либо RPS, либо фиксированная задержка.
type limiter struct {
	mu       sync.Mutex
	interval time.Duration
	next     time.Time
}

func newLimiter(delay time.Duration, rps int) *limiter {
	switch {
	case rps > 0:
		return &limiter{interval: time.Second / time.Duration(rps)}
	default:
		return &limiter{interval: delay}
	}
}

func (l *limiter) wait() {
	if l == nil || l.interval <= 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if l.next.After(now) {
		time.Sleep(l.next.Sub(now))
		now = time.Now()
	}
	l.next = now.Add(l.interval)
}

// crawler хранит состояние обхода: клиент, опции и отчёт.
type crawler struct {
	opts    Options
	client  *http.Client
	limiter *limiter
	report  Report
}

// Analyze — тонкая точка входа: валидирует опции, запускает обход и возвращает JSON-отчёт.
func Analyze(ctx context.Context, opts Options) ([]byte, error) {
	opts = opts.withDefaults()
	if err := opts.validate(); err != nil {
		return nil, err
	}

	c := &crawler{
		opts:    opts,
		client:  opts.HTTPClient,
		limiter: newLimiter(opts.Delay, opts.RPS),
		report: Report{
			RootURL:     opts.URL,
			Depth:       opts.Depth,
			GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		},
	}
	if err := c.run(ctx); err != nil {
		return nil, err
	}
	return c.marshal()
}

// withDefaults заполняет нулевые значения опций разумными значениями по умолчанию.
func (o Options) withDefaults() Options {
	if o.Depth <= 0 {
		o.Depth = defaultDepth
	}
	if o.Retries < 0 {
		o.Retries = defaultRetries
	}
	if o.Timeout <= 0 {
		o.Timeout = defaultTimeout
	}
	if o.Concurrency <= 0 {
		o.Concurrency = defaultConcurrency
	}
	if o.UserAgent == "" {
		o.UserAgent = defaultUserAgent
	}
	if o.HTTPClient == nil {
		o.HTTPClient = &http.Client{}
	}
	return o
}

func (o Options) validate() error {
	if strings.TrimSpace(o.URL) == "" {
		return errors.New("url is required")
	}
	parsed, err := neturl.Parse(o.URL)
	if err != nil {
		return fmt.Errorf("invalid url %q: %w", o.URL, err)
	}
	if (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return fmt.Errorf("invalid url %q: expected absolute http(s) link", o.URL)
	}
	return nil
}

func (c *crawler) run(ctx context.Context) error {
	status, body, fetchErr := c.fetch(ctx, c.opts.URL)

	page := PageResult{
		URL:          c.opts.URL,
		Depth:        0,
		BrokenLinks:  []BrokenLink{},
		DiscoveredAt: time.Now().UTC().Format(time.RFC3339),
	}
	switch {
	case fetchErr != nil:
		page.Status = "error"
		page.Error = fetchErr.Error()
	case status >= 200 && status < 400:
		page.HTTPStatus = status
		page.Status = "ok"
		page.SEO = extractSEO(body)
		page.BrokenLinks = c.findBrokenLinks(ctx, c.opts.URL, body)
	default:
		page.HTTPStatus = status
		page.Status = "error"
		page.Error = fmt.Sprintf("unexpected http status: %d", status)
		page.SEO = extractSEO(body)
	}

	c.report.Pages = append(c.report.Pages, page)
	return nil
}

// fetch выполняет GET-запрос с повторными попытками и учётом лимита скорости.
// Повторы — для сетевых ошибок и ответов 5xx. Все запросы идут через c.client.
func (c *crawler) fetch(ctx context.Context, pageURL string) (int, []byte, error) {
	var (
		lastErr    error
		lastStatus int
	)

	for attempt := 0; attempt <= c.opts.Retries; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return 0, nil, ctx.Err()
			case <-time.After(c.opts.Timeout):
			}
		}
		if err := ctx.Err(); err != nil {
			return 0, nil, err
		}
		c.limiter.wait()

		status, body, err := c.attempt(ctx, pageURL)
		if err == nil {
			return status, body, nil
		}
		lastErr, lastStatus = err, status
	}

	return lastStatus, nil, lastErr
}

// attempt выполняет один GET-запрос и читает тело ответа.
// Гарантированно закрывает тело ответа
// через defer на любом пути выхода — включая ранние return при ошибках.
func (c *crawler) attempt(ctx context.Context, pageURL string) (int, []byte, error) {
	reqCtx, cancel := context.WithTimeout(ctx, c.opts.Timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, pageURL, nil)
	if err != nil {
		return 0, nil, fmt.Errorf("build request %q: %w", pageURL, err)
	}
	req.Header.Set("User-Agent", c.opts.UserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml")

	resp, err := c.client.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("request %q: %w", pageURL, err)
	}

	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 500 {
		return resp.StatusCode, nil, fmt.Errorf("server responded with status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodySize))
	if err != nil {
		return resp.StatusCode, nil, fmt.Errorf("read body %q: %w", pageURL, err)
	}
	return resp.StatusCode, body, nil
}

// findBrokenLinks собирает все ссылки страницы и проверяет их доступность.
// В результат попадают только реально «ломающиеся» ссылки: HTTP 4xx/5xx
// или сетевой сбой при запросе.
func (c *crawler) findBrokenLinks(ctx context.Context, pageURL string, body []byte) []BrokenLink {
	links := extractLinks(pageURL, body)
	broken := make([]BrokenLink, 0, len(links))
	for _, link := range links {
		if ctx.Err() != nil {
			break
		}
		if bl, ok := c.checkLink(ctx, link); ok {
			broken = append(broken, bl)
		}
	}
	return broken
}

// checkLink запрашивает ссылку и сообщает, битая ли она.
// Второе значение true означает, что ресурс недоступен (4xx/5xx или ошибка сети).
// Способ проверки (HEAD/GET) не влияет на итог: важно лишь, получен ли успешный ответ.
func (c *crawler) checkLink(ctx context.Context, linkURL string) (BrokenLink, bool) {
	reqCtx, cancel := context.WithTimeout(ctx, c.opts.Timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, linkURL, nil)
	if err != nil {
		return BrokenLink{URL: linkURL, Error: err.Error()}, true
	}
	req.Header.Set("User-Agent", c.opts.UserAgent)
	req.Header.Set("Accept", "*/*")

	resp, err := c.client.Do(req)
	if err != nil {
		return BrokenLink{URL: linkURL, Error: err.Error()}, true
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxBodySize))

	if resp.StatusCode >= 400 {
		return BrokenLink{URL: linkURL, StatusCode: resp.StatusCode}, true
	}
	return BrokenLink{}, false
}

// extractLinks возвращает абсолютные уникальные http(s)-ссылки, найденные в HTML.
// Относительные адреса разрешаются относительно pageURL. Ссылки с пустыми
// значениями и неподдерживаемыми схемами (mailto:, javascript:, tel:, data:)
// игнорируются, а «якоря» на ту же страницу не считаются отдельным ресурсом.
func extractLinks(pageURL string, body []byte) []string {
	base, err := neturl.Parse(pageURL)
	if err != nil {
		return nil
	}
	doc, err := html.Parse(bytes.NewReader(body))
	if err != nil {
		return nil
	}

	seen := make(map[string]struct{})
	links := make([]string, 0)

	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			for _, attr := range []string{"href", "src"} {
				if abs, ok := resolveLink(base, attrValue(n, attr)); ok {
					if _, dup := seen[abs]; !dup {
						seen[abs] = struct{}{}
						links = append(links, abs)
					}
				}
			}
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(doc)

	return links
}

// attrValue возвращает значение атрибута узла или пустую строку.
func attrValue(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

// resolveLink превращает сырое значение атрибута в абсолютную http(s)-ссылку.
// Возвращает false для пустых значений, неподдерживаемых схем и ссылок,
// ведущих на тот же документ (только якорь или query).
func resolveLink(base *neturl.URL, raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	ref, err := neturl.Parse(raw)
	if err != nil {
		return "", false
	}
	if ref.Scheme == "" && ref.Host == "" && ref.Path == "" {
		return "", false
	}
	abs := base.ResolveReference(ref)
	if abs.Scheme != "http" && abs.Scheme != "https" {
		return "", false
	}
	if abs.Host == "" {
		return "", false
	}
	abs.Fragment = ""
	return abs.String(), true
}

func (c *crawler) marshal() ([]byte, error) {
	if c.report.Pages == nil {
		c.report.Pages = []PageResult{}
	}
	if c.opts.IndentJSON {
		return json.MarshalIndent(c.report, "", "  ")
	}
	return json.Marshal(c.report)
}
