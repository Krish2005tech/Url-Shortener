// Command shortener is a personal URL shortener: one binary with the API, the redirects and
// the React pages built in.
//
//	shortener serve                  run the service
//	shortener set-password make      set or reset the password for /make
//	shortener set-password admin     set or reset the password for /admin (ends all admin sessions)
//	shortener backup                 write a consistent copy of the database
//	shortener version
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"shortener/internal/auth"
	"shortener/internal/cli"
	"shortener/internal/clicks"
	"shortener/internal/db"
	"shortener/internal/server"
	"shortener/internal/store"
	"shortener/web"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const (
	defaultDB   = "/var/lib/shortener/shortener.db"
	defaultAddr = "127.0.0.1:8003"
	defaultURL  = "https://go.krish.codes"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func usage(w io.Writer) {
	fmt.Fprint(w, `Usage:
  shortener serve [-addr 127.0.0.1:8003] [-db PATH] [-public-url URL] [-dev]
  shortener set-password make|admin [-db PATH]
  shortener backup [-db PATH] [-dir PATH] [-keep-days 14]
  shortener version

Run every command as the service user, for example:
  sudo -u shortener /opt/shortener/shortener set-password admin
`)
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return 2
	}
	var err error
	switch args[0] {
	case "serve":
		err = serve(args[1:], stderr)
	case "set-password":
		err = setPassword(args[1:], stderr)
	case "backup":
		err = backup(args[1:], stdout)
	case "version", "-version", "--version":
		fmt.Fprintln(stdout, versionString())
		return 0
	case "help", "-h", "-help", "--help":
		usage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown command %q\n\n", args[0])
		usage(stderr)
		return 2
	}
	if err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(stderr, "error:", err)
		}
		return 1
	}
	return 0
}

func versionString() string {
	s := "shortener " + version
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, kv := range bi.Settings {
			if kv.Key == "vcs.revision" && len(kv.Value) >= 7 {
				s += " (" + kv.Value[:7] + ")"
			}
		}
		s += " " + bi.GoVersion
	}
	return s
}

func newLogger(w io.Writer) *slog.Logger {
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{
		// journald already stamps every line with the time.
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey && len(groups) == 0 {
				return slog.Attr{}
			}
			return a
		},
	}))
}

func serve(args []string, stderr io.Writer) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	addr := fs.String("addr", defaultAddr, "address to listen on (keep it on 127.0.0.1 behind nginx)")
	dbPath := fs.String("db", defaultDB, "SQLite database file")
	publicURL := fs.String("public-url", defaultURL, "the address people use; short URLs are built from it")
	dev := fs.Bool("dev", false, "local development: allow a non-Secure cookie and the Vite dev server origin")
	cost := fs.Int("bcrypt-cost", auth.DefaultCost, "bcrypt cost for new password hashes")
	ttl := fs.Duration("session-ttl", 7*24*time.Hour, "how long an admin sign-in lasts")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if err := cli.RefuseRoot("serve"); err != nil {
		return err
	}
	log := newLogger(stderr)

	explicitURL := false
	fs.Visit(func(f *flag.Flag) { explicitURL = explicitURL || f.Name == "public-url" })
	if *dev && !explicitURL {
		*publicURL = "http://" + strings.Replace(*addr, "127.0.0.1", "localhost", 1)
	}
	pub, err := url.Parse(*publicURL)
	if err != nil || (pub.Scheme != "https" && pub.Scheme != "http") || pub.Host == "" || pub.Path != "" {
		return fmt.Errorf("-public-url must look like https://go.krish.codes, got %q", *publicURL)
	}
	if pub.Scheme != "https" && !*dev {
		return errors.New("-public-url must be https outside -dev mode, because the session cookie is Secure")
	}
	if *cost < 10 || *cost > 14 {
		return fmt.Errorf("-bcrypt-cost must be 10-14, got %d", *cost)
	}
	host, port, err := net.SplitHostPort(*addr)
	if err != nil {
		return fmt.Errorf("-addr: %w", err)
	}
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		log.Warn("listening on a non-loopback address; normally only nginx should reach this service", "addr", *addr)
	}
	if *dev {
		log.Warn("DEVELOPMENT MODE: the session cookie is not Secure. Never use -dev on the server.")
	}

	static, err := web.Dist()
	if err != nil {
		return err
	}
	d, err := db.Open(*dbPath)
	if err != nil {
		return err
	}
	defer d.Close()
	ctx := context.Background()
	applied, err := d.Migrate(ctx)
	if err != nil {
		return err
	}
	if len(applied) > 0 {
		log.Info("applied database migrations", "versions", fmt.Sprint(applied))
	}

	st := store.New(d, nil)
	pw := &auth.Passwords{Store: st, Hasher: auth.NewHasher(*cost, 1, 4, 3*time.Second)}
	for _, k := range []auth.Kind{auth.Make, auth.Admin} {
		if err := pw.Verify(ctx, k, ""); errors.Is(err, auth.ErrNotSet) {
			log.Warn("password not set; the related page refuses every request until you run set-password", "password", string(k))
		}
	}
	rec := clicks.New(st, 1024, 256, 3*time.Second, log)

	srv, err := server.New(server.Options{
		Config: server.Config{
			PublicURL:  pub,
			Dev:        *dev,
			SessionTTL: *ttl,
			ExtraOrigins: []string{
				"http://localhost:5173", "http://127.0.0.1:5173",
				"http://localhost:" + port, "http://127.0.0.1:" + port,
			},
		},
		Store: st, Passwords: pw, Clicks: rec, Log: log, Static: static,
	})
	if err != nil {
		return err
	}

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		return fmt.Errorf("cannot listen on %s (is another program using the port?): %w", *addr, err)
	}
	hs := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}

	sigCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	cleanCtx, cancelClean := context.WithCancel(ctx)
	go srv.CleanSessions(cleanCtx, time.Hour)

	errc := make(chan error, 1)
	go func() { errc <- hs.Serve(ln) }()
	log.Info("listening", "addr", *addr, "public_url", pub.String(), "version", versionString())

	select {
	case err := <-errc:
		cancelClean()
		rec.Close(ctx)
		return err
	case <-sigCtx.Done():
	}

	log.Info("shutting down")
	shCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := hs.Shutdown(shCtx); err != nil {
		log.Warn("some requests did not finish in time", "err", err)
	}
	cancelClean()
	if err := rec.Close(shCtx); err != nil {
		log.Error("could not write all queued clicks", "err", err)
	}
	st2 := rec.Stats()
	log.Info("stopped", "clicks_written", st2.Written, "clicks_dropped", st2.Dropped, "clicks_skipped", st2.Skipped)
	return nil
}

func setPassword(args []string, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("say which password: set-password make or set-password admin")
	}
	kind, err := auth.ParseKind(args[0])
	if err != nil {
		return err
	}
	fs := flag.NewFlagSet("set-password", flag.ContinueOnError)
	dbPath := fs.String("db", defaultDB, "SQLite database file")
	cost := fs.Int("bcrypt-cost", auth.DefaultCost, "bcrypt cost")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return errors.New("passwords are never taken as arguments; you will be asked for it")
	}
	if err := cli.RefuseRoot("set-password " + string(kind)); err != nil {
		return err
	}
	pw, err := cli.PromptPassword(kind, os.Stdin, stderr)
	if err != nil {
		return err
	}
	if err := cli.SetPassword(context.Background(), *dbPath, kind, pw, *cost); err != nil {
		return err
	}
	if kind == auth.Admin {
		fmt.Fprintln(stderr, "The admin password is set. Every admin session was signed out. It works at once; no restart needed.")
	} else {
		fmt.Fprintln(stderr, "The make password is set. It works at once; no restart needed.")
	}
	return nil
}

func backup(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	dbPath := fs.String("db", defaultDB, "SQLite database file")
	dir := fs.String("dir", "/var/lib/shortener/backups", "folder for backups")
	keep := fs.Int("keep-days", 14, "delete backups older than this many days")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if err := cli.RefuseRoot("backup"); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	res, err := cli.Backup(ctx, *dbPath, *dir, *keep, time.Now())
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "backup written: %s (%d links, integrity ok)\n", res.File, res.Links)
	for _, r := range res.Removed {
		fmt.Fprintf(stdout, "deleted old backup: %s\n", r)
	}
	return nil
}
