# Парсер сайтов (Go)

[![hexlet-check](https://github.com/VictoriscominG/go-from-scratch-project-316/actions/workflows/hexlet-check.yml/badge.svg)](https://github.com/VictoriscominG/go-from-scratch-project-316/actions) [![CI](https://github.com/VictoriscominG/go-from-scratch-project-316/actions/workflows/ci.yml/badge.svg)](https://github.com/VictoriscominG/go-from-scratch-project-316/actions/workflows/ci.yml) [![Coverage](https://sonarcloud.io/api/project_badges/measure?project=VictoriscominG_go-from-scratch-project-316&metric=coverage)](https://sonarcloud.io/summary/new_code?id=VictoriscominG_go-from-scratch-project-316)

Консольный парсер сайтов на Go: обходит страницы, проверяет ссылки и статические
файлы, собирает SEO-метрики и формирует JSON-отчёт.

Учебный проект [Хекслета](https://ru.hexlet.io/programs/go-from-scratch).
Как это должно работать: [видео с разбором](https://files.hexlet.app/a/yh0n1r).

## Быстрый старт

    make build
    bin/hexlet-go-crawler --help
    make run URL=https://example.com

## Команды

- `make build` — собрать бинарник в `bin/`;
- `make test` — запустить тесты с гонками и покрытием;
- `make run URL=<адрес>` — запустить краулер (без URL выведет справку);
- `make lint` — прогнать golangci-lint (если установлен).

## Установка

Требуется Go 1.26.12 или новее (проверить: `go version`).

```bash
git clone https://github.com/VictoriscominG/go-from-scratch-project-316.git
cd go-from-scratch-project-316
make build
```

После сборки бинарник появится в `bin/hexlet-go-crawler`. Для запуска тестов
нужен только `make`. Для линтера дополнительно установите `golangci-lint`.
Переменные окружения не требуются.

## Использование

### Базовый запуск

    bin/hexlet-go-crawler https://example.com

По умолчанию краулер обходит сайт на глубину 10 и печатает JSON-отчёт в stdout.

### Основные флаги

    bin/hexlet-go-crawler --depth 2 --rps 5 --retries 2 https://example.com

- `--depth 2` — глубина обхода (подробнее — «Глубина обхода»);
- `--rps 5` — не чаще 5 запросов в секунду (подробнее — «Скорость обхода»);
- `--retries 2` — до двух повторных попыток (подробнее — «Повторные попытки»);
- `--timeout 5s` — таймаут на один запрос (по умолчанию `15s`);
- `--workers 4` — число параллельных воркеров (по умолчанию `4`);
- `--user-agent "my-crawler/1.0"` — свой User-Agent;
- `--delay 200ms` — фиксированная пауза между запросами.

Полный список флагов: `bin/hexlet-go-crawler --help`.

### Сохранение отчёта в файл

    bin/hexlet-go-crawler --depth 1 https://example.com > report.json

### Использование как библиотеки

Пакет `code/crawler` подключается напрямую. Публичная точка входа — Analyze(ctx, opts): она принимает контекст (для отмены обхода) и структуру Options, возвращает JSON-отчёт в виде []byte и ошибку.

```go
package main

import (
	"context"
	"fmt"
	"log"

	"code/crawler"
)

func main() {
	report, err := crawler.Analyze(context.Background(), crawler.Options{
		URL:   "https://example.com",
		Depth: 2,
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(string(report))
}
```
HTTP-клиент подменяется через поле Options.HTTPClient. В продакшене используется стандартный &http.Client{}; в тестах достаточно передать свой клиент (например, с мок-транспортом), чтобы обход шёл без реальных сетевых вызовов.

### Демонстрация работы (asciinema)

[![Демонстрация Парсера сайтов](https://asciinema.org/a/KVy2czjvKiEwWW2X.svg)](https://asciinema.org/a/KVy2czjvKiEwWW2X)

## Глубина обхода

Параметр `--depth` управляет тем, насколько глубоко краулер следует по ссылкам
внутри исходного домена.

- Стартовая страница (та, что передана аргументом) имеет `depth = 0`.
- Её прямые ссылки — `depth = 1`, ссылки на них — `depth = 2` и так далее.
- Значение `--depth` задаёт максимальное число уровней обхода: при `--depth 1`
  обходится только стартовая страница, при `--depth 2` — стартовая страница и
  её прямые ссылки, и так далее.
- Переходы выполняются только внутри исходного домена. Ссылки на внешние
  домены не обходятся как страницы, но по-прежнему проверяются на доступность и
  могут попасть в `broken_links`.
- Каждая страница встречается в отчёте `pages` не более одного раза, а поле
  `depth` в её записи показывает расстояние от стартового URL.
- Страницы в `pages` отсортированы по URL в алфавитном порядке.

По умолчанию `--depth` равен `10`. Изменить значение можно флагом командной
строки:

    bin/hexlet-go-crawler --depth 2 https://example.com

## Скорость обхода

Краулер может замедляться, чтобы не создавать избыточную нагрузку на сайт.
Ограничение действует на уровне всего процесса: соседние HTTP-запросы (включая
проверку ссылок) разделены заданным интервалом независимо от числа воркеров.

- `--delay <duration>` — фиксированная пауза между запросами. Формат — длительность
  Go: `200ms`, `1s`, `1m` (например `--delay=200ms`).
- `--rps <int>` — целевое число запросов в секунду (например `--rps=5`).
  Если заданы оба параметра, приоритет у `--rps`.
- Если не задан ни один параметр, скорость не ограничивается.

В структуре `Options` за скорость отвечают поля `Delay time.Duration` и `RPS int`.
Отмена контекста немедленно прерывает ожидание и не приводит к зависанию.

Пример ограничения до 5 запросов в секунду:

    bin/hexlet-go-crawler --rps 5 https://example.com

## Повторные попытки

Параметр `--retries` задаёт максимальное число повторных попыток запроса
(по умолчанию `1`). Всего выполняется не более `--retries + 1` обращений.

Повтор выполняется только для временных проблем:

- сетевые сбои (ошибка соединения, таймаут);
- HTTP `429 Too Many Requests`;
- HTTP `5xx` (ошибки сервера).

«Постоянные» ответы (например, `404`) и успешные ответы (`2xx`/`3xx`) повторов
не вызывают. Между попытками выдерживается небольшая ненулевая пауза, чтобы не
создавать бурст запросов. В отчёт попадает результат последней попытки: успех
или ошибка (для ссылок — запись в `broken_links`). Отмена контекста немедленно
прекращает ожидание и дальнейшие попытки.

В структуре `Options` за повторы отвечают поля `Retries int` и
`RetryBackoff time.Duration`.

Пример: до двух повторных попыток.

    bin/hexlet-go-crawler --retries 2 https://example.com

## Ассеты страницы

Для каждой успешно скачанной страницы в отчёте есть поле `assets` — картинки,
скрипты и стили со страницы:

    {
      "url": "https://example.com/static/logo.png",
      "type": "image",
      "status_code": 200,
      "size_bytes": 12345
    }

- `type` — `image`, `script` или `style`; для прочих ресурсов с `src` — `other`.
- Ассеты отсортированы по типу (image, затем script, затем style), внутри одного типа — по URL.
- `size_bytes` берётся из заголовка `Content-Length`, а если его нет — считается
  по телу ответа. Если размер определить не удалось, он равен `0`, а причина
  записана в `error`.
- При ответе с кодом `4xx`/`5xx` ассет всё равно попадает в отчёт: код в
  `status_code`, сообщение в `error`.
- Один и тот же ассет (по полному URL) скачивается один раз; на других страницах
  данные берутся из кэша.

## Формат отчёта (JSON)

Краулер отдаёт JSON-отчёт. Временные поля (`generated_at`, `discovered_at`) — в формате ISO 8601.

    {
      "root_url": "https://example.com",
      "depth": 1,
      "generated_at": "2024-06-01T12:34:56Z",
      "pages": [
        {
          "url": "https://example.com",
          "depth": 0,
          "http_status": 200,
          "status": "ok",
          "seo": {
            "has_title": true,
            "title": "Example title",
            "has_description": true,
            "description": "Example description",
            "has_h1": true
          },
          "broken_links": [
            {
              "url": "https://example.com/missing",
              "status_code": 404,
              "error": "Not Found"
            }
          ],
          "assets": [
            {
              "url": "https://example.com/static/logo.png",
              "type": "image",
              "status_code": 200,
              "size_bytes": 12345
            }
          ],
          "discovered_at": "2024-06-01T12:34:56Z"
        }
      ]
    }

Если страницу не удалось скачать (сетевая ошибка), отчёт выглядит иначе: http_status равен 0, status — "error", а broken_links и assets равны null, потому что содержимое страницы недоступно:

    {
      "url": "http://missing.test",
      "depth": 0,
      "http_status": 0,
      "status": "error",
      "error": "Get \"http://missing.test\": dial tcp: lookup missing.test: no such host",
      "broken_links": null,
      "assets": null
    }

Поля:

- `root_url` — стартовый адрес; `depth` — заданная глубина; `generated_at` — время сборки отчёта.
- `pages` — список страниц. У каждой: `url`, `depth` (расстояние от старта),
  `http_status`, `status` (`ok`/`error`), `error`, `seo`, `broken_links`, `assets`,
  `discovered_at`.
- Поле error присутствует только при ошибке — пустое значение не сериализуется (то же правило действует
  для error в broken_links и assets).
- `seo` — `has_title`/`title`, `has_description`/`description`, `has_h1`.
- `broken_links` — битые ссылки: `url`, `status_code`, `error`.
- `assets` — файлы страницы: `url`, `type`, `status_code`, `size_bytes`, `error`.

### Важное примечание по формату JSON

В тексте задания указано требование «все ключи обязательны», и приведён эталонный JSON, где поле error присутствует даже у успешных страниц. Однако актуальные тесты проекта (фикстуры) ожидают другое поведение:

Поле error выводится только при наличии ошибки. У успешных страниц и ассетов этого ключа нет (используется тег omitempty).
У страниц, которые не удалось скачать из‑за сетевой ошибки, поля broken_links и assets равны null, а не пустым массивам.
Реализация приведена в соответствие с фикстурами — именно они определяют успешное прохождение тестов в CI.

Флаг `IndentJSON` меняет только форматирование (пробелы и переносы), но не
содержимое и порядок ключей. CLI печатает отчёт как есть и добавляет один
завершающий перевод строки.

## Стек

- Go
- [golang.org/x/net/html](https://pkg.go.dev/golang.org/x/net/html) — разбор HTML;
- [goquery](https://github.com/PuerkitoBio/goquery) — поиск SEO-тегов (title, description, h1);
- [urfave/cli/v3](https://github.com/urfave/cli) — разбор аргументов командной строки;
- golangci-lint — линтер;
- GitHub Actions и SonarCloud — CI, тесты с `-race` и покрытие.

---

<details>
<summary>Автоматические тесты Хекслета</summary>

Тесты запускаются на каждый коммит. За запуск отвечает файл `.github/workflows/hexlet-check.yml` — не удаляйте и не переименовывайте ни его, ни репозиторий.

</details>

## О Хекслете

[Хекслет](https://ru.hexlet.io/) — школа программирования: авторские программы обучения с практикой, поддержкой наставников и реальными проектами, которые остаются в резюме. Этот репозиторий — один из таких проектов.
