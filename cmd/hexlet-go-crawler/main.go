package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/urfave/cli/v3"

	"code/code/crawler"
)

func main() {
	cmd := &cli.Command{
		Name:  "hexlet-go-crawler",
		Usage: "analyze a website structure",
		Flags: []cli.Flag{
			&cli.IntFlag{Name: "depth", Value: 10, Usage: "crawl depth"},
			&cli.IntFlag{Name: "retries", Value: 1, Usage: "number of retries for failed requests"},
			&cli.DurationFlag{Name: "delay", Usage: "delay between requests (example: 200ms, 1s)"},
			&cli.DurationFlag{Name: "timeout", Value: 15 * time.Second, Usage: "per-request timeout"},
			&cli.IntFlag{Name: "rps", Usage: "limit requests per second (overrides delay)"},
			&cli.StringFlag{Name: "user-agent", Usage: "custom user agent"},
			&cli.IntFlag{Name: "workers", Value: 4, Usage: "number of concurrent workers"},
		},
		Action: run,
	}

	if err := cmd.Run(context.Background(), os.Args); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		// По требованиям проекта утилита завершается без паники и с кодом выхода 0.
		os.Exit(0)
	}
}

func run(ctx context.Context, cmd *cli.Command) error {
	if cmd.Args().Len() == 0 {
		return cli.ShowAppHelp(cmd)
	}

	opts := crawler.Options{
		URL:         cmd.Args().First(),
		Depth:       cmd.Int("depth"),
		Retries:     cmd.Int("retries"),
		Delay:       cmd.Duration("delay"),
		Timeout:     cmd.Duration("timeout"),
		RPS:         cmd.Int("rps"),
		UserAgent:   cmd.String("user-agent"),
		Concurrency: cmd.Int("workers"),
		IndentJSON:  true,
		// В продакшене — стандартный клиент; в тестах подменяется через Options.
		HTTPClient: &http.Client{},
	}

	report, err := crawler.Analyze(ctx, opts)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return nil
	}
	printReport(os.Stdout, report)
	return nil
}

// printReport печатает отчёт как есть и добавляет завершающий перевод строки.
func printReport(w io.Writer, report []byte) {
	_, _ = w.Write(report)
	_, _ = io.WriteString(w, "\n")
}
