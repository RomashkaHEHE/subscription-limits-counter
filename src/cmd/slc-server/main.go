// slc-server: the monitoring backend. Configuration via environment:
//
//	SLC_ADDR            listen address            (default 127.0.0.1:8130)
//	SLC_DATA            data directory            (default ./data)
//	SLC_PUBLIC_URL      public https URL          (required)
//	SLC_PROVIDER_URL    provider base URL         (default https://ai.fffq.uk)
//	SLC_PROVIDER_HOSTS  comma list of hosts agents count (default: host of SLC_PROVIDER_URL)
//	SLC_POLL            provider poll interval    (default 20s)
//	SLC_GITHUB_REPO     owner/name with agent releases (optional)
//	SLC_RELEASE_TOKEN   secret for POST /api/release/hook (optional)
//	SLC_SOURCE_URL      link to the source code   (optional)
package main

import (
	"context"
	"log"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"slc/server"
)

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func main() {
	cfg := server.Config{
		Addr:         env("SLC_ADDR", "127.0.0.1:8130"),
		DataDir:      env("SLC_DATA", "./data"),
		PublicURL:    strings.TrimRight(env("SLC_PUBLIC_URL", "http://127.0.0.1:8130"), "/"),
		ProviderURL:  strings.TrimRight(env("SLC_PROVIDER_URL", "https://ai.fffq.uk"), "/"),
		GitHubRepo:   os.Getenv("SLC_GITHUB_REPO"),
		ReleaseToken: os.Getenv("SLC_RELEASE_TOKEN"),
		SourceURL:    os.Getenv("SLC_SOURCE_URL"),
	}
	cfg.PollEvery, _ = time.ParseDuration(env("SLC_POLL", "20s"))
	if cfg.PollEvery < 5*time.Second {
		cfg.PollEvery = 5 * time.Second
	}
	if h := os.Getenv("SLC_PROVIDER_HOSTS"); h != "" {
		for _, x := range strings.Split(h, ",") {
			cfg.ProviderHosts = append(cfg.ProviderHosts, strings.ToLower(strings.TrimSpace(x)))
		}
	} else if u, err := url.Parse(cfg.ProviderURL); err == nil {
		cfg.ProviderHosts = []string{strings.ToLower(u.Hostname())}
	}
	if cfg.SourceURL == "" && cfg.GitHubRepo != "" {
		cfg.SourceURL = "https://github.com/" + cfg.GitHubRepo
	}
	s, err := server.New(cfg)
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := s.Run(ctx); err != nil {
		log.Fatal(err)
	}
}
