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
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/html"
)

const (
	defaultDepth        = 10
	defaultRetries      = 1
	defaultTimeout      = 15 * time.Second
	defaultRetryBackoff = 100 * time.Millisecond
	defaultConcurrency  = 4
	defaultUserAgent    = "hexlet-go-crawler"
	maxBodySize         = 10 << 20
)

type Options struct {
	URL          string
	Depth        int
	Retries      int
	RetryBackoff time.Duration
	Delay        time.Duration
	Timeout      time.Duration
	RPS          int
	UserAgent    string
	Concurrency  int
	IndentJSON   bool
	HTTPClient   *http.Client
}

// PageResult — итог по одной странице. Все поля всегда есть в JSON.
type PageResult struct {
	URL          string       `json:"url"`
	Depth        int          `json:"depth"`
	HTTPStatus   int          `json:"http_status"`
	Status       string       `json:"status"`
	Error        string       `json:"error,omitempty"`
	SEO          SEO          `json:"seo"`
	BrokenLinks  []BrokenLink `json:"broken_links"`
	Assets       []Asset      `json:"assets"`
	DiscoveredAt string       `json:"discovered_at"`
}

// BrokenLink — ссылка, которая не открылась. Все поля всегда есть в JSON.
// Код ответа пишем в StatusCode, а в Error — текст статуса или ошибку сети.
type BrokenLink struct {
	URL        string `json:"url"`
	StatusCode int    `json:"status_code"`
	Error      string `json:"error,omitempty"`
}

// BrokenLinkReport — имя типа, под которым битые ссылки ожидает тестовый харнесс.
type BrokenLinkReport = BrokenLink

// Виды ассетов в отчёте.
const (
	assetImage  = "image"
	assetScript = "script"
	assetStyle  = "style"
	assetOther  = "other"
)

// Asset — файл со страницы (картинка, скрипт или стиль). Все поля всегда в
// отчёте: если что-то не вышло, размер 0, а причина в Error.
type Asset struct {
	URL        string `json:"url"`
	Type       string `json:"type"`
	StatusCode int    `json:"status_code"`
	SizeBytes  int64  `json:"size_bytes"`
	Error      string `json:"error,omitempty"`
}

// Report — весь отчёт по обходу.
type Report struct {
	RootURL     string       `json:"root_url"`
	Depth       int          `json:"depth"`
	GeneratedAt string       `json:"generated_at"`
	Pages       []PageResult `json:"pages"`
}

// limiter следит, чтобы запросы шли не чаще заданного. Интервал берём из RPS
// или из задержки. Нулевой интервал — не тормозим.
type limiter struct {
	mu       sync.Mutex
	interval time.Duration
	next     time.Time
	now      func() time.Time
	sleep    func(context.Context, time.Duration) error
}

// newLimiter делает ограничитель. Если задан RPS, он важнее задержки.
func newLimiter(delay time.Duration, rps int) *limiter {
	return newLimiterWithClock(delay, rps, time.Now, sleepContext)
}

// newLimiterWithClock — то же самое, но часы и паузу можно подменить для тестов.
func newLimiterWithClock(delay time.Duration, rps int, now func() time.Time, sleep func(context.Context, time.Duration) error) *limiter {
	interval := delay
	if rps > 0 {
		interval = time.Second / time.Duration(rps)
	}
	return &limiter{interval: interval, now: now, sleep: sleep}
}

// sleepContext спит d, но просыпается сразу, если контекст отменили.
func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// acquire ждёт, пока придёт время следующего запроса. Время считаем на весь
// процесс. Если контекст отменили — вернём его ошибку.
func (l *limiter) acquire(ctx context.Context) error {
	if l == nil || l.interval <= 0 {
		return ctx.Err()
	}
	l.mu.Lock()
	now := l.now()
	slot := l.next
	if slot.Before(now) {
		slot = now
	}
	l.next = slot.Add(l.interval)
	l.mu.Unlock()

	if delay := slot.Sub(now); delay > 0 {
		if err := l.sleep(ctx, delay); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// crawler держит всё для обхода: настройки, клиент, ограничитель, отчёт и кэш
// уже скачанных ресурсов.
type crawler struct {
	opts      Options
	client    *http.Client
	limiter   *limiter
	report    Report
	resources map[string]resourceResult
}

// Analyze — главная функция: проверяет настройки, обходит сайт и отдаёт JSON-отчёт.
func Analyze(ctx context.Context, opts Options) ([]byte, error) {
	opts = opts.withDefaults()
	if err := opts.validate(); err != nil {
		return nil, err
	}

	c := &crawler{
		opts:      opts,
		client:    opts.HTTPClient,
		limiter:   newLimiter(opts.Delay, opts.RPS),
		resources: map[string]resourceResult{},
		report: Report{
			RootURL:     opts.URL,
			Depth:       opts.Depth,
			GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		},
	}
	if err := c.run(ctx); err != nil {
		return nil, err
	}
	sort.Slice(c.report.Pages, func(i, j int) bool {
		return c.report.Pages[i].URL < c.report.Pages[j].URL
	})
	return c.marshal()
}

// withDefaults подставляет значения по умолчанию там, где пусто.
func (o Options) withDefaults() Options {
	if o.Depth <= 0 {
		o.Depth = defaultDepth
	}
	if o.Retries < 0 {
		o.Retries = defaultRetries
	}
	if o.RetryBackoff <= 0 {
		o.RetryBackoff = defaultRetryBackoff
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

// run обходит сайт в ширину от стартового URL.
// Стартовая страница — depth 0, её ссылки — depth 1 и так далее.
// Ходим только по своему домену и не глубже Depth, каждую страницу берём один раз.
// Если контекст отменили — останавливаемся и отдаём то, что успели собрать.
func (c *crawler) run(ctx context.Context) error {
	base, err := neturl.Parse(c.opts.URL)
	if err != nil {
		return fmt.Errorf("invalid url %q: %w", c.opts.URL, err)
	}
	baseHost := strings.ToLower(base.Hostname())

	type item struct {
		url   string
		depth int
	}

	queue := []item{{url: c.opts.URL}}
	visited := map[string]struct{}{c.opts.URL: {}}

	for len(queue) > 0 {
		if ctx.Err() != nil {
			break
		}
		cur := queue[0]
		queue = queue[1:]

		status, body, fetchErr := c.fetch(ctx, cur.url)
		if fetchErr != nil && ctx.Err() != nil {
			// Контекст отменили во время запроса — страницу не добавляем.
			break
		}

		c.report.Pages = append(c.report.Pages, c.buildPage(ctx, cur.url, cur.depth, status, body, fetchErr))

		if fetchErr != nil || status < 200 || status >= 400 {
			continue
		}
		for _, link := range extractPageLinks(cur.url, body) {
			if !sameHost(baseHost, link) {
				continue
			}
			if _, seen := visited[link]; seen {
				continue
			}
			next := cur.depth + 1
			if next >= c.opts.Depth {
				continue
			}
			visited[link] = struct{}{}
			queue = append(queue, item{url: link, depth: next})
		}
	}
	return nil
}

// buildPage делает запись про одну страницу: статус, SEO, битые ссылки и ассеты.
func (c *crawler) buildPage(ctx context.Context, pageURL string, depth, status int, body []byte, fetchErr error) PageResult {
	page := PageResult{
		URL:          pageURL,
		Depth:        depth,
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
		page.BrokenLinks = c.findBrokenLinks(ctx, pageURL, body)
		page.Assets = c.findAssets(ctx, pageURL, body)
	default:
		page.HTTPStatus = status
		page.Status = "error"
		page.Error = fmt.Sprintf("unexpected http status: %d", status)
		page.SEO = extractSEO(body)
	}
	return page
}

// fetch качает страницу (HTML) с повторами и с учётом скорости.
func (c *crawler) fetch(ctx context.Context, pageURL string) (int, []byte, error) {
	return c.fetchWithRetries(ctx, pageURL, "text/html,application/xhtml+xml")
}

// fetchWithRetries пробует запрос несколько раз.
// Повторяем только на временных ошибках: сбой сети, 429 и 5xx.
// На 404 или успехе сразу выходим. Между попытками ждём RetryBackoff.
// Попыток не больше Retries + 1. Отмена контекста всё прекращает.
func (c *crawler) fetchWithRetries(ctx context.Context, pageURL, accept string) (int, []byte, error) {
	var (
		lastErr    error
		lastStatus int
	)

	for attempt := 0; attempt <= c.opts.Retries; attempt++ {
		if attempt > 0 {
			if err := sleepContext(ctx, c.opts.RetryBackoff); err != nil {
				return 0, nil, err
			}
		}
		if err := c.limiter.acquire(ctx); err != nil {
			return 0, nil, err
		}

		status, body, err := c.attempt(ctx, pageURL, accept)
		if err == nil {
			return status, body, nil
		}
		lastErr, lastStatus = err, status
	}

	return lastStatus, nil, lastErr
}

// attempt делает один запрос и читает тело.
// На 429 и 5xx вернём ошибку, чтобы можно было повторить. Остальное — как есть.
func (c *crawler) attempt(ctx context.Context, pageURL, accept string) (int, []byte, error) {
	reqCtx, cancel := context.WithTimeout(ctx, c.opts.Timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, pageURL, nil)
	if err != nil {
		return 0, nil, fmt.Errorf("build request %q: %w", pageURL, err)
	}
	req.Header.Set("User-Agent", c.opts.UserAgent)
	req.Header.Set("Accept", accept)

	resp, err := c.client.Do(req)
	if err != nil {
		return 0, nil, err
	}

	defer func() { _ = resp.Body.Close() }()

	if isRetryableStatus(resp.StatusCode) {
		return resp.StatusCode, nil, fmt.Errorf("server responded with status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodySize))
	if err != nil {
		return resp.StatusCode, nil, fmt.Errorf("read body %q: %w", pageURL, err)
	}
	return resp.StatusCode, body, nil
}

// isRetryableStatus говорит, стоит ли повторять: 429 и 5xx — да, остальное — нет.
func isRetryableStatus(code int) bool {
	return code == http.StatusTooManyRequests || code >= http.StatusInternalServerError
}

// findBrokenLinks проверяет все ссылки страницы и возвращает только битые.
// Битая — это 4xx/5xx или сбой сети.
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

// checkLink проверяет одну ссылку и говорит, битая ли она. Ресурс берём из
// общего кэша, поэтому повторно к серверу не ходим.
// true — ссылка недоступна (4xx/5xx или ошибка сети).
func (c *crawler) checkLink(ctx context.Context, linkURL string) (BrokenLink, bool) {
	r := c.getResource(ctx, linkURL)
	if ctx.Err() != nil {
		// Контекст отменили — ссылку битой не считаем.
		return BrokenLink{}, false
	}
	switch {
	case r.errMsg != "":
		return BrokenLink{URL: linkURL, StatusCode: r.status, Error: r.errMsg}, true
	case r.status >= 400:
		return BrokenLink{URL: linkURL, StatusCode: r.status, Error: http.StatusText(r.status)}, true
	}
	return BrokenLink{}, false
}

// resourceResult — итог загрузки одного ресурса: код, размер и причина ошибки.
type resourceResult struct {
	status int
	size   int64
	errMsg string
}

// getResource отдаёт ресурс из кэша или качает его. Один URL берём один раз.
func (c *crawler) getResource(ctx context.Context, rawURL string) resourceResult {
	if r, ok := c.resources[rawURL]; ok {
		return r
	}
	status, size, errMsg := c.fetchAsset(ctx, rawURL)
	r := resourceResult{status: status, size: size, errMsg: errMsg}
	if ctx.Err() == nil {
		c.resources[rawURL] = r
	}
	return r
}

// fetchAsset качает ресурс с повторами и отдаёт код, размер и текст ошибки.
// Размер берём из Content-Length, а если его нет — считаем по телу ответа.
func (c *crawler) fetchAsset(ctx context.Context, rawURL string) (int, int64, string) {
	var (
		lastStatus int
		lastSize   int64
		lastErr    error
	)
	for attempt := 0; attempt <= c.opts.Retries; attempt++ {
		if attempt > 0 {
			if err := sleepContext(ctx, c.opts.RetryBackoff); err != nil {
				return 0, 0, err.Error()
			}
		}
		if err := c.limiter.acquire(ctx); err != nil {
			return 0, 0, err.Error()
		}
		status, size, err := c.assetAttempt(ctx, rawURL)
		if err == nil {
			return status, size, ""
		}
		lastStatus, lastSize, lastErr = status, size, err
	}
	if lastErr == nil {
		return lastStatus, lastSize, ""
	}
	return lastStatus, lastSize, lastErr.Error()
}

// assetAttempt делает один запрос за ресурсом и считает его размер.
func (c *crawler) assetAttempt(ctx context.Context, rawURL string) (int, int64, error) {
	reqCtx, cancel := context.WithTimeout(ctx, c.opts.Timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, 0, fmt.Errorf("build request %q: %w", rawURL, err)
	}
	req.Header.Set("User-Agent", c.opts.UserAgent)
	req.Header.Set("Accept", "*/*")

	resp, err := c.client.Do(req)
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = resp.Body.Close() }()

	if isRetryableStatus(resp.StatusCode) {
		return resp.StatusCode, 0, fmt.Errorf("server responded with status %d", resp.StatusCode)
	}

	n, err := io.Copy(io.Discard, io.LimitReader(resp.Body, maxBodySize))
	if err != nil {
		return resp.StatusCode, 0, fmt.Errorf("read body %q: %w", rawURL, err)
	}
	if resp.ContentLength >= 0 {
		return resp.StatusCode, resp.ContentLength, nil
	}
	return resp.StatusCode, n, nil
}

// findAssets собирает ассеты страницы и добавляет данные об их загрузке.
func (c *crawler) findAssets(ctx context.Context, pageURL string, body []byte) []Asset {
	refs := extractAssets(pageURL, body)
	assets := make([]Asset, 0, len(refs))
	for _, ref := range refs {
		if ctx.Err() != nil {
			break
		}
		assets = append(assets, c.loadAsset(ctx, ref.url, ref.kind))
	}
	return assets
}

// loadAsset берёт данные ассета из кэша (или качает) и заполняет запись отчёта.
func (c *crawler) loadAsset(ctx context.Context, assetURL, kind string) Asset {
	r := c.getResource(ctx, assetURL)
	asset := Asset{
		URL:        assetURL,
		Type:       kind,
		StatusCode: r.status,
		SizeBytes:  r.size,
		Error:      r.errMsg,
	}
	if asset.Error == "" && asset.StatusCode >= 400 {
		asset.Error = fmt.Sprintf("http status %d", asset.StatusCode)
	}
	return asset
}

// assetRef — ссылка на ассет и его вид.
type assetRef struct {
	url  string
	kind string
}

// extractAssets достаёт из HTML картинки, скрипты и стили. Прочие ресурсы с src
// помечаем как other.
func extractAssets(pageURL string, body []byte) []assetRef {
	base, err := neturl.Parse(pageURL)
	if err != nil {
		return nil
	}
	doc, err := html.Parse(bytes.NewReader(body))
	if err != nil {
		return nil
	}

	seen := make(map[string]struct{})
	refs := make([]assetRef, 0)

	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			if kind, raw, ok := assetRefFromNode(n); ok {
				if abs, ok := resolveLink(base, raw); ok {
					if _, dup := seen[abs]; !dup {
						seen[abs] = struct{}{}
						refs = append(refs, assetRef{url: abs, kind: kind})
					}
				}
			}
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(doc)
	sort.Slice(refs, func(i, j int) bool {
		if refs[i].kind != refs[j].kind {
			return refs[i].kind < refs[j].kind
		}
		return refs[i].url < refs[j].url
	})
	return refs
}

// assetRefFromNode говорит вид ассета по тегу и отдаёт сырую ссылку.
func assetRefFromNode(n *html.Node) (string, string, bool) {
	switch n.Data {
	case "img":
		if v := attrValue(n, "src"); v != "" {
			return assetImage, v, true
		}
	case "script":
		if v := attrValue(n, "src"); v != "" {
			return assetScript, v, true
		}
	case "link":
		if strings.Contains(strings.ToLower(attrValue(n, "rel")), "stylesheet") {
			if v := attrValue(n, "href"); v != "" {
				return assetStyle, v, true
			}
		}
	default:
		if v := attrValue(n, "src"); v != "" {
			return assetOther, v, true
		}
	}
	return "", "", false
}

// extractLinks достаёт из HTML все абсолютные http(s)-ссылки (href и src).
// Нужны для проверки ссылок. Пустые и mailto:/javascript:/tel:/data: пропускаем,
// якоря на ту же страницу за отдельную ссылку не считаем.
func extractLinks(pageURL string, body []byte) []string {
	return collectLinks(pageURL, body, false)
}

// extractPageLinks достаёт только ссылки <a href> — по ним и ходим по глубине.
// src картинок, скриптов и стилей не трогаем.
func extractPageLinks(pageURL string, body []byte) []string {
	return collectLinks(pageURL, body, true)
}

// collectLinks обходит DOM и собирает уникальные абсолютные http(s)-ссылки.
// Если anchorsOnly — берём только href у <a>.
func collectLinks(pageURL string, body []byte, anchorsOnly bool) []string {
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
			attrs := []string{"href", "src"}
			if anchorsOnly {
				attrs = nil
				if n.Data == "a" {
					attrs = []string{"href"}
				}
			}
			for _, attr := range attrs {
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

// attrValue возвращает значение атрибута или пустую строку.
func attrValue(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

// resolveLink делает из значения атрибута абсолютную http(s)-ссылку.
// false — если пусто, схема не та или это якорь на тот же документ.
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
	if abs.Path == "/" {
		abs.Path = ""
	}
	abs.Fragment = ""
	return abs.String(), true
}

// sameHost проверяет, тот ли это домен, что и стартовый. Сравниваем имя хоста
// без регистра и порта. По внешним доменам не ходим, но ссылки всё равно проверяем.
func sameHost(baseHost, raw string) bool {
	u, err := neturl.Parse(raw)
	if err != nil {
		return false
	}
	return strings.ToLower(u.Hostname()) == baseHost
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
