// trackbench: in-house measurement of pure-Go (CGO_ENABLED=0) embedded storage
// engines on a synthetic Pattern Card workload. One engine per build tag.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Card struct {
	ID          int
	Fingerprint string
	Signature   string
	Symbols     string
	Files       string
	Text        string
}

type Store interface {
	Open(dir string) error
	InsertBatch(cards []Card) error
	Search(tokens []string, limit int) (int, error)
	SetAnd(and bool) // true: all tokens must match; false: any token may match
	Exact(fp string) (int, error)
	Close() error
}

// Set by exactly one engine file (build tag).
var (
	engineName = "none"
	newStore   func() Store
	storeInfo  func(Store) map[string]string
)

var parts = []string{"parse", "token", "buffer", "index", "handle", "socket", "stream", "config", "session", "router",
	"cache", "queue", "worker", "schema", "cursor", "lock", "mutex", "channel", "context", "request", "response",
	"header", "cookie", "render", "layout", "widget", "module", "plugin", "driver", "engine", "store", "tree", "node",
	"edge", "graph", "hash", "digest", "cipher", "codec", "frame", "packet", "retry", "timeout", "deadline", "cancel",
	"flush", "commit", "rollback", "migrate", "snapshot", "replica", "leader", "shard", "bucket", "tenant", "policy",
	"quota", "audit", "metric", "trace"}

func makeVocab(r *rand.Rand, n int) []string {
	seen := map[string]bool{}
	out := make([]string, 0, n)
	for len(out) < n {
		k := 2 + r.Intn(2)
		var b strings.Builder
		for i := 0; i < k; i++ {
			p := parts[r.Intn(len(parts))]
			if i > 0 {
				p = strings.ToUpper(p[:1]) + p[1:]
			}
			b.WriteString(p)
		}
		s := b.String()
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func genCards(n int, seed int64) []Card {
	r := rand.New(rand.NewSource(seed))
	vocab := makeVocab(r, 5000)
	zipf := rand.NewZipf(r, 1.1, 1, uint64(len(vocab)-1))
	pick := func() string { return vocab[zipf.Uint64()] }
	pickN := func(k int) string {
		t := make([]string, k)
		for i := range t {
			t[i] = pick()
		}
		return strings.Join(t, " ")
	}
	file := func() string {
		return fmt.Sprintf("internal/%s/%s.go", parts[r.Intn(len(parts))], parts[r.Intn(len(parts))])
	}
	cards := make([]Card, n)
	for i := range cards {
		sig := fmt.Sprintf("panic: %s at %s:%d", pickN(5), file(), 1+r.Intn(900))
		h := sha256.Sum256([]byte(sig + "#" + strconv.Itoa(i)))
		nf := 2 + r.Intn(3)
		fs := make([]string, nf)
		for j := range fs {
			fs[j] = file()
		}
		cards[i] = Card{
			ID:          i + 1,
			Fingerprint: hex.EncodeToString(h[:]),
			Signature:   sig,
			Symbols:     pickN(3 + r.Intn(4)),
			Files:       strings.Join(fs, " "),
			Text:        pickN(120),
		}
	}
	return cards
}

func genQueries(cards []Card, q int, seed int64) [][]string {
	r := rand.New(rand.NewSource(seed))
	out := make([][]string, q)
	for i := range out {
		f := strings.Fields(cards[r.Intn(len(cards))].Text)
		out[i] = []string{f[r.Intn(len(f))], f[r.Intn(len(f))], f[r.Intn(len(f))]}
	}
	return out
}

// docFreq counts, per token, how many cards contain it in Text or Symbols.
func docFreq(cards []Card) map[string]int {
	df := map[string]int{}
	for _, c := range cards {
		seen := map[string]bool{}
		for _, t := range strings.Fields(c.Text + " " + c.Symbols) {
			if !seen[t] {
				seen[t] = true
				df[t]++
			}
		}
	}
	return df
}

// genRareQueries picks, for a random card, its 3 distinct tokens with the lowest document frequency.
func genRareQueries(cards []Card, df map[string]int, q int, seed int64) [][]string {
	r := rand.New(rand.NewSource(seed))
	out := make([][]string, q)
	for i := range out {
		c := cards[r.Intn(len(cards))]
		seen := map[string]bool{}
		var toks []string
		for _, t := range strings.Fields(c.Text + " " + c.Symbols) {
			if !seen[t] {
				seen[t] = true
				toks = append(toks, t)
			}
		}
		sort.Slice(toks, func(a, b int) bool {
			if df[toks[a]] != df[toks[b]] {
				return df[toks[a]] < df[toks[b]]
			}
			return toks[a] < toks[b]
		})
		out[i] = toks[:3]
	}
	return out
}

func medianDF(qs [][]string, df map[string]int) int {
	var v []int
	for _, q := range qs {
		for _, t := range q {
			v = append(v, df[t])
		}
	}
	sort.Ints(v)
	return v[len(v)/2]
}

func timeQueries(s Store, qs [][]string) (map[string]float64, int) {
	lat := make([]time.Duration, 0, len(qs))
	zero := 0
	for _, q := range qs {
		t := time.Now()
		h, err := s.Search(q, 5)
		lat = append(lat, time.Since(t))
		if err != nil {
			fail("variant search", err)
		}
		if h == 0 {
			zero++
		}
	}
	return pcts(lat), zero
}

func dirFiles(dir string) map[string]int64 {
	out := map[string]int64{}
	filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			if strings.Count(rel, string(filepath.Separator)) == 0 {
				out[rel] = info.Size()
			} else {
				out[strings.SplitN(rel, string(filepath.Separator), 2)[0]+"/*"] += info.Size()
			}
		}
		return nil
	})
	return out
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000.0 }

func pcts(d []time.Duration) map[string]float64 {
	sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
	at := func(p float64) float64 { return ms(d[int(float64(len(d)-1)*p)]) }
	return map[string]float64{"p50_ms": at(0.50), "p95_ms": at(0.95), "p99_ms": at(0.99), "max_ms": ms(d[len(d)-1])}
}

func rssKB() map[string]int {
	out := map[string]int{}
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(b), "\n") {
		for _, k := range []string{"VmRSS", "VmHWM"} {
			if strings.HasPrefix(line, k+":") {
				f := strings.Fields(line)
				if len(f) >= 2 {
					v, _ := strconv.Atoi(f[1])
					out[k+"_kB"] = v
				}
			}
		}
	}
	return out
}

func dirBytes(dir string) int64 {
	var total int64
	filepath.Walk(dir, func(_ string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			total += info.Size()
		}
		return nil
	})
	return total
}

func fail(what string, err error) {
	fmt.Fprintf(os.Stderr, "FAIL %s: %v\n", what, err)
	os.Exit(1)
}

func settle(d time.Duration) map[string]int {
	runtime.GC()
	debug.FreeOSMemory()
	time.Sleep(d)
	runtime.GC()
	debug.FreeOSMemory()
	return rssKB()
}

func main() {
	mode := flag.String("mode", "load", "load|idle|baseline")
	dir := flag.String("dir", "data/x", "data directory")
	n := flag.Int("n", 10000, "number of cards")
	flag.Parse()

	out := map[string]any{"engine": engineName, "mode": *mode, "n": *n, "goos": runtime.GOOS, "goarch": runtime.GOARCH,
		"go": runtime.Version(), "numcpu": runtime.NumCPU()}
	emit := func() {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", " ")
		enc.Encode(out)
	}

	if *mode == "baseline" || newStore == nil {
		out["rss_idle"] = settle(3 * time.Second)
		emit()
		return
	}

	cards := genCards(*n, 42)
	queries := genQueries(cards, 2200, 7)

	if *mode == "idle" {
		s := newStore()
		t0 := time.Now()
		if err := s.Open(*dir); err != nil {
			fail("open", err)
		}
		hits, err := s.Search(queries[0], 5)
		if err != nil {
			fail("search", err)
		}
		out["open_plus_first_search_ms"] = ms(time.Since(t0))
		out["first_search_hits"] = hits
		if _, err := s.Exact(cards[0].Fingerprint); err != nil {
			fail("exact", err)
		}
		cards, queries = nil, nil
		out["rss_idle_after_one_query"] = settle(3 * time.Second)
		if storeInfo != nil {
			out["info"] = storeInfo(s)
		}
		s.Close()
		emit()
		return
	}

	// ---- load mode ----
	os.RemoveAll(*dir)
	if err := os.MkdirAll(*dir, 0o700); err != nil {
		fail("mkdir", err)
	}
	s := newStore()
	if err := s.Open(*dir); err != nil {
		fail("open", err)
	}
	t0 := time.Now()
	for i := 0; i < len(cards); i += 500 {
		j := i + 500
		if j > len(cards) {
			j = len(cards)
		}
		if err := s.InsertBatch(cards[i:j]); err != nil {
			fail("insert", err)
		}
	}
	ins := time.Since(t0)
	out["insert_total_s"] = ins.Seconds()
	out["insert_cards_per_s"] = float64(len(cards)) / ins.Seconds()
	if err := s.Close(); err != nil {
		fail("close", err)
	}
	out["disk_bytes_after_load"] = dirBytes(*dir)
	out["disk_files_after_load"] = dirFiles(*dir)

	s = newStore()
	t0 = time.Now()
	if err := s.Open(*dir); err != nil {
		fail("reopen", err)
	}
	if _, err := s.Search(queries[0], 5); err != nil {
		fail("first search", err)
	}
	out["reopen_plus_first_search_ms"] = ms(time.Since(t0))

	for i := 0; i < 200; i++ { // warm-up
		if _, err := s.Search(queries[i], 5); err != nil {
			fail("warm search", err)
		}
	}
	lat := make([]time.Duration, 0, 2000)
	totalHits := 0
	for i := 200; i < 2200; i++ {
		t := time.Now()
		h, err := s.Search(queries[i], 5)
		lat = append(lat, time.Since(t))
		if err != nil {
			fail("search", err)
		}
		totalHits += h
	}
	out["search_bm25_top5_3tokens"] = pcts(lat)
	out["search_total_hits"] = totalHits

	lat = lat[:0]
	found := 0
	for i := 0; i < 2000; i++ {
		t := time.Now()
		h, err := s.Exact(cards[(i*7)%len(cards)].Fingerprint)
		lat = append(lat, time.Since(t))
		if err != nil {
			fail("exact", err)
		}
		found += h
	}
	out["exact_fingerprint_lookup"] = pcts(lat)
	out["exact_found"] = found

	lat = lat[:0]
	nonsenseHits := 0
	for i := 0; i < 200; i++ {
		t := time.Now()
		h, err := s.Search([]string{"zzqx" + strconv.Itoa(i), "qqvw" + strconv.Itoa(i)}, 5)
		lat = append(lat, time.Since(t))
		if err != nil {
			fail("nonsense", err)
		}
		nonsenseHits += h
	}
	out["search_nonsense"] = pcts(lat)
	out["search_nonsense_hits"] = nonsenseHits

	// query-shape variants (1000 queries each, top 5)
	df := docFreq(cards)
	freqQ := queries[200:1200]
	rareQ := genRareQueries(cards, df, 1000, 11)
	variants := map[string]any{
		"median_doc_freq_of_frequency_weighted_tokens": medianDF(freqQ, df),
		"median_doc_freq_of_rare_tokens":               medianDF(rareQ, df),
	}
	s.SetAnd(false)
	p, z := timeQueries(s, rareQ)
	variants["or_3_rarest_tokens"] = map[string]any{"latency": p, "queries_with_zero_hits": z}
	s.SetAnd(true)
	p, z = timeQueries(s, freqQ)
	variants["and_3_frequency_weighted_tokens"] = map[string]any{"latency": p, "queries_with_zero_hits": z}
	p, z = timeQueries(s, rareQ)
	variants["and_3_rarest_tokens"] = map[string]any{"latency": p, "queries_with_zero_hits": z}
	s.SetAnd(false)
	out["query_shape_variants"] = variants

	// concurrency: 4 readers + 1 writer (1 card per transaction) for 3 s
	var rOK, rErr, wOK, wErr int64
	var firstErr atomic.Value
	deadline := time.Now().Add(3 * time.Second)
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := g; time.Now().Before(deadline); i++ {
				if _, err := s.Search(queries[i%len(queries)], 5); err != nil {
					atomic.AddInt64(&rErr, 1)
					firstErr.CompareAndSwap(nil, "read: "+err.Error())
				} else {
					atomic.AddInt64(&rOK, 1)
				}
			}
		}(g)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		extra := genCards(200000, 99)
		for i := 0; time.Now().Before(deadline) && i < len(extra); i++ {
			c := extra[i]
			c.ID = *n + 1 + i
			if err := s.InsertBatch([]Card{c}); err != nil {
				atomic.AddInt64(&wErr, 1)
				firstErr.CompareAndSwap(nil, "write: "+err.Error())
			} else {
				atomic.AddInt64(&wOK, 1)
			}
		}
	}()
	wg.Wait()
	conc := map[string]any{"seconds": 3, "readers": 4, "writers": 1, "reads_ok": rOK, "read_errors": rErr,
		"writes_ok_1card_txn": wOK, "write_errors": wErr}
	if v := firstErr.Load(); v != nil {
		conc["first_error"] = v
	}
	out["concurrency"] = conc

	cards, queries = nil, nil
	out["rss_after_workload"] = settle(5 * time.Second)
	if storeInfo != nil {
		out["info"] = storeInfo(s)
	}
	if err := s.Close(); err != nil {
		fail("final close", err)
	}
	out["disk_bytes_final"] = dirBytes(*dir)
	emit()
}
