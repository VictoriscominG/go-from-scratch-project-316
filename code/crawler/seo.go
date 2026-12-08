package crawler

import (
	"bytes"
	"strings"

	"github.com/PuerkitoBio/goquery"
)

// SEO — базовые SEO-показатели страницы: наличие и содержимое ключевых
// тегов title, meta[name=description] и h1.
//
// Поля has_* отражают факт обнаружения соответствующего тега, а текстовые
// поля содержат очищенный человекочитаемый текст. Если элемент отсутствует,
// флаг has_* равен false, а соответствующее текстовое поле пусто.
type SEO struct {
	HasTitle       bool   `json:"has_title"`
	Title          string `json:"title"`
	HasDescription bool   `json:"has_description"`
	Description    string `json:"description"`
	HasH1          bool   `json:"has_h1"`
}

// extractSEO разбирает HTML-документ и извлекает базовые SEO-теги.
//
// Способ разбора не влияет на форму результата: возвращается всегда один и
// тот же набор полей. Текстовые значения нормализуются (схлопывание пробелов
// и обрезка краёв), а HTML-сущности раскодируются парсером (например,
// последовательность & превращается в одиночный символ &).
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

// extractTitle извлекает тег <title>: флаг наличия и очищенный текст.
func extractTitle(doc *goquery.Document) (bool, string) {
	title := doc.Find("title").First()
	if title.Length() == 0 {
		return false, ""
	}
	return true, cleanText(title.Text())
}

// extractDescription извлекает содержимое <meta name="description">.
// Имя тега сравнивается без учёта регистра и лишних пробелов.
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

// extractH1 сообщает, присутствует ли на странице тег <h1>.
func extractH1(doc *goquery.Document) bool {
	return doc.Find("h1").Length() > 0
}

// cleanText приводит текст к человекочитаемому виду: обрезает пробелы по краям
// и схлопывает любые последовательности пробельных символов (включая переводы
// строк и табы) в один пробел.
func cleanText(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
