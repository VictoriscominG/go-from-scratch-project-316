# Парсер сайтов (Go)

[![hexlet-check](https://github.com/VictoriscominG/go-from-scratch-project-316/actions/workflows/hexlet-check.yml/badge.svg)](https://github.com/VictoriscominG/go-from-scratch-project-316/actions) [![CI](https://github.com/VictoriscominG/go-from-scratch-project-316/actions/workflows/ci.yml/badge.svg)](https://github.com/VictoriscominG/go-from-scratch-project-316/actions/workflows/ci.yml) [![Coverage](https://sonarcloud.io/api/project_badges/measure?project=VictoriscominG_go-from-scratch-project-316&metric=coverage)](https://sonarcloud.io/summary/new_code?id=VictoriscominG_go-from-scratch-project-316)

Консольный парсер сайтов на Go: обходит страницы, проверяет ссылки и статические
файлы, собирает SEO-метрики и формирует JSON-отчёт.

## Быстрый старт

    make build
    bin/hexlet-go-crawler --help
    make run URL=https://example.com

## Команды

- `make build` — собрать бинарник в `bin/`;
- `make test` — запустить тесты с гонками и покрытием;
- `make run URL=<адрес>` — запустить краулер (без URL выведет справку);
- `make lint` — прогнать golangci-lint (если установлен).

## Примеры запуска

    bin/hexlet-go-crawler https://example.com
    bin/hexlet-go-crawler --depth 2 --workers 8 https://example.test

Учебный проект Хекслета: https://ru.hexlet.io/programs/go-from-scratch
Как это должно работать: https://files.hexlet.app/a/yh0n1r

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

## Стек

- Go

## Установка

<!-- Опишите установку: клонирование, зависимости, переменные окружения -->

```bash
git clone https://github.com/VictoriscominG/go-from-scratch-project-316.git
cd go-from-scratch-project-316
```

## Использование

<!-- Добавьте примеры запуска и запись asciinema — именно это смотрит работодатель -->

---

<details>
<summary>Автоматические тесты Хекслета</summary>

Тесты запускаются на каждый коммит. За запуск отвечает файл `.github/workflows/hexlet-check.yml` — не удаляйте и не переименовывайте ни его, ни репозиторий.

</details>

## О Хекслете

[Хекслет](https://ru.hexlet.io/) — школа программирования: авторские программы обучения с практикой, поддержкой наставников и реальными проектами, которые остаются в резюме. Этот репозиторий — один из таких проектов.
