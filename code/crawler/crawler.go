package crawler

import (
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
	URL        string `json:"url"`
	Depth      int    `json:"depth"`
	HTTPStatus int    `json:"http_status"`
	Status     string `json:"status"`
	Error      string `json:"error"`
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
	status, _, fetchErr := c.fetch(ctx, c.opts.URL)

	page := PageResult{URL: c.opts.URL, Depth: 0}
	switch {
	case fetchErr != nil:
		page.Status = "error"
		page.Error = fetchErr.Error()
	case status >= 200 && status < 400:
		page.HTTPStatus = status
		page.Status = "ok"
	default:
		page.HTTPStatus = status
		page.Status = "error"
		page.Error = fmt.Sprintf("unexpected http status: %d", status)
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

func (c *crawler) marshal() ([]byte, error) {
	if c.report.Pages == nil {
		c.report.Pages = []PageResult{}
	}
	if c.opts.IndentJSON {
		return json.MarshalIndent(c.report, "", "  ")
	}
	return json.Marshal(c.report)
}
