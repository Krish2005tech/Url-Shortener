// Command loadgen puts load on a running shortener to measure its memory use.
//
// It runs, at the same time:
//   - redirect requests for the given codes (the hot path, with click tracking),
//   - requests for unknown codes (404 page),
//   - /healthz,
//   - admin logins with a deliberately wrong password, to keep bcrypt and its limiter busy.
//
// With -make N it first creates N links through /api/make, prompting for the make password.
// It never reads passwords from arguments.
//
//	loadgen -base http://127.0.0.1:8003 -origin https://go.krish.codes -codes abc,def -duration 60s
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/term"
)

type stats struct {
	mu        sync.Mutex
	latencies map[string][]time.Duration
	statuses  map[string]map[int]int
	errors    atomic.Int64
}

func (s *stats) add(kind string, d time.Duration, status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.latencies[kind] = append(s.latencies[kind], d)
	if s.statuses[kind] == nil {
		s.statuses[kind] = map[int]int{}
	}
	s.statuses[kind][status]++
}

func pct(ds []time.Duration, p float64) time.Duration {
	if len(ds) == 0 {
		return 0
	}
	i := int(float64(len(ds)-1) * p)
	return ds[i]
}

func main() {
	base := flag.String("base", "http://127.0.0.1:8003", "shortener address")
	origin := flag.String("origin", "https://go.krish.codes", "Origin header for POST requests")
	codes := flag.String("codes", "", "comma-separated existing codes to request")
	makeN := flag.Int("make", 0, "create this many links first (asks for the make password)")
	workers := flag.Int("workers", 20, "concurrent redirect workers")
	logins := flag.Int("logins", 4, "concurrent wrong-password login workers")
	duration := flag.Duration("duration", 60*time.Second, "how long to run")
	flag.Parse()

	client := &http.Client{
		Timeout: 20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse // measure the shortener, not the destination
		},
		Transport: &http.Transport{MaxIdleConnsPerHost: *workers + *logins + 4},
	}

	var list []string
	for _, c := range strings.Split(*codes, ",") {
		if c = strings.TrimSpace(c); c != "" {
			list = append(list, c)
		}
	}
	if *makeN > 0 {
		created, err := makeLinks(client, *base, *origin, *makeN)
		if err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		list = append(list, created...)
	}
	if len(list) == 0 {
		fmt.Fprintln(os.Stderr, "give -codes or -make")
		os.Exit(2)
	}

	st := &stats{latencies: map[string][]time.Duration{}, statuses: map[string]map[int]int{}}
	stop := time.Now().Add(*duration)
	var wg sync.WaitGroup
	run := func(kind string, n int, req func(i int) *http.Request) {
		for w := 0; w < n; w++ {
			wg.Add(1)
			go func(w int) {
				defer wg.Done()
				for i := w; time.Now().Before(stop); i += n {
					r := req(i)
					t0 := time.Now()
					res, err := client.Do(r)
					if err != nil {
						st.errors.Add(1)
						continue
					}
					io.Copy(io.Discard, res.Body)
					res.Body.Close()
					st.add(kind, time.Since(t0), res.StatusCode)
				}
			}(w)
		}
	}
	run("redirect", *workers, func(i int) *http.Request {
		r, _ := http.NewRequest("GET", *base+"/"+list[i%len(list)], nil)
		r.Header.Set("Referer", fmt.Sprintf("https://ref%d.example/post", i%7))
		return r
	})
	run("not_found", 2, func(i int) *http.Request {
		r, _ := http.NewRequest("GET", fmt.Sprintf("%s/zz%06d", *base, i%1000000), nil)
		return r
	})
	run("healthz", 1, func(int) *http.Request {
		r, _ := http.NewRequest("GET", *base+"/healthz", nil)
		return r
	})
	run("login_wrong", *logins, func(int) *http.Request {
		r, _ := http.NewRequest("POST", *base+"/api/admin/login", strings.NewReader(`{"password":"deliberately-wrong-password"}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", *origin)
		return r
	})

	fmt.Printf("running %s with %d redirect workers and %d login workers...\n", *duration, *workers, *logins)
	wg.Wait()

	kinds := make([]string, 0, len(st.latencies))
	for k := range st.latencies {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	secs := duration.Seconds()
	fmt.Printf("\n%-12s %8s %8s %8s %8s %8s  %s\n", "kind", "count", "req/s", "p50", "p95", "p99", "statuses")
	for _, k := range kinds {
		ds := st.latencies[k]
		sort.Slice(ds, func(i, j int) bool { return ds[i] < ds[j] })
		fmt.Printf("%-12s %8d %8.0f %8s %8s %8s  %v\n", k, len(ds), float64(len(ds))/secs,
			pct(ds, .5).Round(time.Microsecond*100), pct(ds, .95).Round(time.Microsecond*100),
			pct(ds, .99).Round(time.Microsecond*100), st.statuses[k])
	}
	fmt.Printf("transport errors: %d\n", st.errors.Load())
}

func makeLinks(client *http.Client, base, origin string, n int) ([]string, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return nil, fmt.Errorf("-make needs a terminal to ask for the make password")
	}
	fmt.Fprint(os.Stderr, "Make password: ")
	pw, err := term.ReadPassword(fd)
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return nil, err
	}
	var codes []string
	for i := 0; i < n; i++ {
		body := fmt.Sprintf(`{"url":"https://example.com/loadtest/%d","code":"","password":%q}`, i, string(pw))
		r, _ := http.NewRequest("POST", base+"/api/make", bytes.NewReader([]byte(body)))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", origin)
		res, err := client.Do(r)
		if err != nil {
			return nil, err
		}
		b, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != http.StatusCreated {
			return nil, fmt.Errorf("make link %d: %d %s", i, res.StatusCode, b)
		}
		var made struct {
			Link struct {
				Code string `json:"code"`
			} `json:"link"`
		}
		if err := json.Unmarshal(b, &made); err != nil || made.Link.Code == "" {
			return nil, fmt.Errorf("make link %d: unexpected answer %s", i, b)
		}
		codes = append(codes, made.Link.Code)
	}
	fmt.Fprintf(os.Stderr, "created %d links (delete them in /admin afterwards): %s\n", len(codes), strings.Join(codes, ","))
	return codes, nil
}
