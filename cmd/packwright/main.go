// SPDX-License-Identifier: GPL-3.0-or-later

// Command packwright is the XDCC download application: a persistent queue,
// an HTTP API and a web UI on top of the xdcc library.
package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/KRDucky/xdcc-core/internal/api"
	"github.com/KRDucky/xdcc-core/internal/database"
	"github.com/KRDucky/xdcc-core/internal/downloads"
	"github.com/KRDucky/xdcc-core/internal/webui"
)

var version = "dev" // set by the build

func main() {
	check := flag.Bool("healthcheck", false, "ask the running app whether it is ready, and exit")
	show := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	var err error
	switch {
	case *show:
		fmt.Println(version)
	case *check:
		err = healthcheck()
	default:
		err = run()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "packwright:", err)
		os.Exit(1)
	}
}

func env(name, otherwise string) string { return cmp.Or(os.Getenv(name), otherwise) }

func listen() string { return env("PACKWRIGHT_LISTEN", ":5510") }

// readyURL is where an app that listens on addr answers from inside.
func readyURL(addr string) (string, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", err
	}
	if ip := net.ParseIP(host); host == "" || ip != nil && ip.IsUnspecified() {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/api/v1/ready", nil
}

func healthcheck() error {
	url, err := readyURL(listen())
	if err != nil {
		return err
	}
	c := http.Client{Timeout: 5 * time.Second}
	res, err := c.Get(url)
	if err != nil {
		return err
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return errors.New(res.Status)
	}
	return nil
}

func run() error {
	var level slog.Level
	if err := level.UnmarshalText([]byte(env("PACKWRIGHT_LOG_LEVEL", "info"))); err != nil {
		return fmt.Errorf("PACKWRIGHT_LOG_LEVEL: %w", err)
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	proxies, err := api.ParseProxies(os.Getenv("PACKWRIGHT_TRUSTED_PROXIES"))
	if err != nil {
		return fmt.Errorf("PACKWRIGHT_TRUSTED_PROXIES: %w", err)
	}
	config := env("PACKWRIGHT_CONFIG_DIR", "/config")
	if err := os.MkdirAll(config, 0o750); err != nil {
		return err
	}
	// Two processes on one queue would fetch everything twice.
	lock, err := os.OpenFile(filepath.Join(config, "packwright.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); errors.Is(err, unix.EWOULDBLOCK) {
		return fmt.Errorf("another packwright already uses %s", config)
	} else if err != nil {
		return fmt.Errorf("locking %s: %w", config, err)
	}
	db, err := database.Open(filepath.Join(config, "packwright.db"))
	if err != nil {
		return fmt.Errorf("opening the database: %w", err)
	}
	defer db.Close()
	m, err := downloads.New(db, downloads.Config{Log: log,
		IncompleteDir: env("PACKWRIGHT_INCOMPLETE_DIR", "/downloads/incomplete"), CompleteDir: env("PACKWRIGHT_COMPLETE_DIR", "/downloads/complete")})
	if err != nil {
		return err
	}
	s, err := api.New(db, m, log, version, proxies)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", listen())
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: s.Handler(webui.Handler()), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: time.Minute, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var wg sync.WaitGroup
	wg.Go(func() { m.Run(ctx) })
	failed := make(chan error, 1)
	go func() { failed <- srv.Serve(ln) }()
	log.Info("ready", "version", version, "address", ln.Addr().String())
	select {
	case err = <-failed:
		stop()
	case <-ctx.Done():
		log.Info("stopping")
	}
	// Requests end before the database closes, also when serving failed.
	s.Close()
	end, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err = errors.Join(err, srv.Shutdown(end))
	wg.Wait()
	return err
}
