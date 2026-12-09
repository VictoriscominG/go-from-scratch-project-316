package crawler

import (
	"bytes"
	"strings"

	"github.com/PuerkitoBio/goquery"
)

// SEO — базовые SEO-теги страницы: title, description и h1.
// has_* показывают, нашли ли тег. Текст уже очищен. Если тега нет, флаг false,
// а текст пустой.
type SEO struct {
	HasTitle       bool   `json:"has_title"`
	Title          string `json:"title"`
	HasDescription bool   `json:"has_description"`
	Description    string `json:"description"`
	HasH1          bool   `json:"has_h1"`
}

// extractSEO разбирает HTML и вытаскивает title, description и h1.
// Текст чистим от лишних пробелов, HTML-сущности раскодируются (например & → &).
func extractSEO(body []byte) SEO {
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return SEO{}
	}

	var seo SEO
	seo.HasTitle, seo.Title = extractTitle(doc)
	seo.HasDescription, seo.Description = extractDescription(doc)
	seo.HasH1 = extractH1(doc)
	return seo
}

// extractTitle достаёт <title>: нашли ли и сам текст.
func extractTitle(doc *goquery.Document) (bool, string) {
	title := doc.Find("title").First()
	if title.Length() == 0 {
		return false, ""
	}
	return true, cleanText(title.Text())
}

// extractDescription достаёт <meta name="description">.
// Имя тега сверяем без учёта регистра и лишних пробелов.
func extractDescription(doc *goquery.Document) (bool, string) {
	var (
		found   bool
		content string
	)
	doc.Find("meta").EachWithBreak(func(_ int, s *goquery.Selection) bool {
		name, _ := s.Attr("name")
		if !strings.EqualFold(strings.TrimSpace(name), "description") {
			return true
		}
		raw, _ := s.Attr("content")
		found = true
		content = cleanText(raw)
		return false
	})
	return found, content
}

// extractH1 говорит, есть ли на странице <h1>.
func extractH1(doc *goquery.Document) bool {
	return doc.Find("h1").Length() > 0
}

// cleanText убирает пробелы по краям и заменяет любые пробельные
// последовательности (пробелы, табы, переводы строк) на один пробел.
func cleanText(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
