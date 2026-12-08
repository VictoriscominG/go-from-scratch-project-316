.PHONY: build tidy test cover run lint lint-fix clean

# Имя и путь собираемого бинарника (относительно корня проекта).
BINARY := bin/hexlet-go-crawler

# Собрать исполняемый файл утилиты в папку bin/.
build:
	go build -o $(BINARY) ./cmd/hexlet-go-crawler

# Приводит в порядок go.mod и go.sum.
tidy:
	go mod tidy

# Запустить все автоматические проверки: тесты всего проекта
# с детектором гонок (-race) и отчётом о покрытии кода тестами (-cover).
test:
	go test -race -cover ./...

# Запустить тесты с формированием файла покрытия coverage.out (для SonarCloud).
cover:
	go test -race -coverprofile=coverage.out -covermode=atomic ./...

# Запустить краулер на указанном сайте.
# Пример: make run URL=https://example.com
# Если URL не передан — вывести подсказку с примером использования.
run:
ifdef URL
	go run ./cmd/hexlet-go-crawler $(URL)
else
	@echo "Usage: make run URL=<https://example.com>"
	go run ./cmd/hexlet-go-crawler
endif

# Запускает линтер для проверки кода
lint:
	golangci-lint run

# Автоматически исправляет ошибки, которые может исправить линтер
lint-fix:
	go golangci-lint run --fix

# Удалить артефакты сборки (папку bin/).
clean:
	rm -rf bin