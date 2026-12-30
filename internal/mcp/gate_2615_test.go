package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/zzet/gortex/internal/config"
	"github.com/zzet/gortex/internal/graph/store_sqlite"
	"github.com/zzet/gortex/internal/graphview"
	"github.com/zzet/gortex/internal/indexer"
	"github.com/zzet/gortex/internal/parser"
	"github.com/zzet/gortex/internal/parser/languages"
	"github.com/zzet/gortex/internal/platform"
	"github.com/zzet/gortex/internal/query"
	"github.com/zzet/gortex/internal/search"
	"go.uber.org/zap"
)

func crSource2615(decl string) []byte {
	text := "package repo\n\nfunc " + decl + "\n// "
	return []byte(text + strings.Repeat("x", 4095-len(text)) + "\n")
}
func crFixture2615(t *testing.T, linked bool, ack func(time.Time)) (*Server, string, string, *indexer.MultiWatcher) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	primary := filepath.Join(root, "repo")
	require.NoError(t, os.Mkdir(primary, 0755))
	put := func(path string, data []byte) {
		require.NoError(t, os.WriteFile(filepath.Join(primary, path), data, 0644))
	}
	put(".gortex.yaml", []byte("workspace: proof-bench\n"))
	put("edit.go", crSource2615("Old() {}"))
	put("keep.go", crSource2615("Caller000() { Old() }"))
	for i := 2; i < 1000; i++ {
		put(fmt.Sprintf("unrelated%05d.go", i), crSource2615(fmt.Sprintf("Other%05d() {}", i)))
	}
	git := func(args ...string) { checkoutMutationGit(t, primary, args...) }
	git("init", "--initial-branch=main")
	git("config", "core.autocrlf", "false")
	git("add", "-A")
	git("commit", "-m", "seed")
	cwd := primary
	if linked {
		cwd = filepath.Join(root, "wt")
		git("worktree", "add", "-b", "feature", cwd)
		require.NoError(t, os.WriteFile(filepath.Join(cwd, "keep.go"), crSource2615("Caller000() { Old()  }"), 0644))
	}
	db, err := store_sqlite.Open(filepath.Join(root, "graph.sqlite"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	cfgPath := filepath.Join(root, "config.yaml")
	gc := &config.GlobalConfig{}
	gc.SetConfigPath(cfgPath)
	require.NoError(t, gc.Save())
	cm, err := config.NewConfigManager(cfgPath)
	require.NoError(t, err)
	reg := parser.NewRegistry()
	languages.RegisterAll(reg)
	bm := search.NewNull()
	logger := zap.NewNop()
	mi := indexer.NewMultiIndexer(db, reg, bm, cm, logger)
	leases := graphview.NewLeaseManager()
	mi.SetOutputGenerationAuthority(indexer.NewOutputGenerationAuthority(leases))
	lc, err := indexer.NewCheckoutLifecycle(indexer.CheckoutLifecycleConfig{MultiIndexer: mi, ConfigManager: cm, Graph: db, Logger: logger, ViewLeases: leases})
	require.NoError(t, err)
	t.Cleanup(func() { _ = lc.Close() })
	registered, err := lc.Register(t.Context(), config.RepoEntry{Path: primary, Name: "repo"}, indexer.TrackSourceCLI)
	require.NoError(t, err)
	require.NoError(t, registered.CatalogErr)
	require.Equal(t, "repo", registered.Prefix)
	mi.CompleteStartupRelations()
	_, err = mi.IncrementalReindexRepo("repo", nil)
	require.NoError(t, err)
	watcher, err := indexer.NewMultiWatcher(mi, map[string]config.WatchConfig{"repo": {Enabled: true, DebounceMs: 150}}, logger)
	require.NoError(t, err)
	watcher.GateSaveTimes(filepath.Join(primary, "keep.go"), ack)
	require.NoError(t, watcher.Start())
	lc.SetWatcherSource(func() indexer.RepoWatcher { return watcher })
	t.Cleanup(func() { lc.SetWatcherSource(nil); require.NoError(t, watcher.Stop()) })
	require.True(t, watcher.TierAuthority("repo"))
	require.False(t, watcher.RepoWatchStatuses()["repo"].PollerFallback)
	eng := query.NewEngine(db)
	eng.SetSearch(bm)
	s := NewServer(eng, db, nil, nil, logger, nil, MultiRepoOptions{MultiIndexer: mi, ConfigManager: cm, CheckoutLifecycle: lc})
	s.SetMaterializer(&graphview.Materializer{Store: db, Catalog: db.Catalog(), Leases: leases})
	s.SetWatcher(watcher)
	t.Cleanup(func() { s.BeginBackgroundClose(); lc.Cancel(); s.DrainBackground() })
	var co string
	if linked {
		w := worktreeSearchStack{srv: s, store: db, lifecycle: lc, primary: primary, worktree: cwd}
		co = w.awaitRoutedCheckout(t)
	}
	return s, cwd, co, watcher
}

type crResponse2615 struct {
	ms                                         float64
	current, fresh, exact, unsupported, failed bool
	detail, id                                 string
}

type gateRow struct {
	Before, After            any `json:",omitempty"`
	Mode                     string
	Save                     int
	Ack, Correct, CPU        float64
	Readers                  []float64
	Link                     string
	Stale, Refused, Unproved int
}

func TestGateImpact2615(t *testing.T) {
	t.Setenv("GORTEX_TOOLS", "facade-v1")
	modes := []string{"indexed", "strict", "readers"}
	if os.Getenv("GATE_MAIN") == "1" {
		modes = []string{"indexed"}
	}
	if os.Getenv("GATE_REVERSE") == "1" && len(modes) > 1 {
		modes = []string{"readers", "strict", "indexed"}
	}
	var all []gateRow
	for _, scenario := range modes {
		t.Run(scenario, func(t *testing.T) {
			var firstAck, armed atomic.Int64
			record := func(at time.Time) { firstAck.CompareAndSwap(0, at.UnixNano()); armed.Add(1) }
			linked := false
			s, cwd, checkID, watcher := crFixture2615(t, linked, record)
			ctx := WithSessionCWD(context.WithoutCancel(t.Context()), cwd)
			handle := s.mcpServer.GetTool("change").Handler
			count := 0
			caller := func() string { return fmt.Sprintf("Caller%03d", count) }
			call := func(mode string) crResponse2615 {
				args := map[string]any{"operation": "impact", "target": map[string]any{"symbol": "repo/edit.go::Old"}, "output": map[string]any{"format": "json", "max_bytes": 0}}
				if linked {
					args["view"] = map[string]any{"kind": "worktree", "checkout_id": checkID}
				}
				if mode != "indexed" {
					args["options"] = map[string]any{"require_fresh": true, "require_exact": mode == "strict", "freshness_scope": "relations", "wait_deadline": time.Now().Add(5 * time.Second).Format(time.RFC3339Nano)}
				}
				req := makeReq("change", args)
				start := time.Now()
				res, err := handle(ctx, req)
				v := crResponse2615{ms: float64(time.Since(start)) / 1e6}
				if err != nil {
					v.failed = true
					v.detail = err.Error()
					return v
				}
				txt, ok := singleTextContent(res)
				if !ok {
					v.failed = true
					v.detail = "no response text"
					return v
				}
				if res.IsError {
					v.failed = true
					v.unsupported = strings.Contains(txt, "committed_base_advance_unimplemented") && strings.Contains(txt, "capability_unavailable")
					v.detail = txt
					return v
				}
				var body struct {
					ByDepth   map[string][]struct{ ID string } `json:"by_depth"`
					Total     int                              `json:"total_affected"`
					Freshness struct {
						Fresh, Exact bool
						CheckoutID   string `json:"checkout_id"`
					}
				}
				if err := json.Unmarshal([]byte(txt), &body); err != nil {
					v.detail = err.Error() + txt
					v.failed = true
					return v
				}
				rows := body.ByDepth["1"]
				v.current = body.Total == 1 && len(rows) == 1 && rows[0].ID == "repo/keep.go::"+caller()
				v.exact = body.Freshness.Exact && (!linked || body.Freshness.CheckoutID == checkID)
				v.fresh = body.Freshness.Fresh
				if v.current {
					v.id = rows[0].ID
				}
				if !v.current || mode == "strict" && (!v.exact || !v.fresh) {
					v.detail = txt
				}
				return v
			}

			mode := scenario
			if mode == "readers" {
				mode = "strict"
			}
			first := call(mode)
			if first.failed || !first.current || mode == "strict" && (!first.fresh || !first.exact) {
				t.Fatalf("initial: %+v", first)
			}
			srcPath := filepath.Join(cwd, "keep.go")
			ms := func(d time.Duration) float64 { return float64(d) / 1e6 }
			emit := func(r gateRow) { all = append(all, r); data, _ := json.Marshal(r); fmt.Printf("GATE2615 %s\n", data) }
			if scenario == "strict" {
				for i := 0; i < 12; i++ {
					c := platform.MarkProcessCPU()
					v := call(mode)
					used, ok := platform.MarkProcessCPU().Since(c)
					require.True(t, ok)
					if v.failed || !v.fresh || !v.exact || !v.current {
						t.Fatalf("warm: %+v", v)
					}
					emit(gateRow{Mode: "warm", Save: i, Correct: v.ms, CPU: ms(used), Link: v.id})
				}
			}
			n := 12
			if runtime.GOOS == "darwin" {
				n = 10
			}
			for i := 0; i < n; i++ {
				count++
				r := gateRow{Mode: scenario, Save: i}
				width := 1
				if scenario == "readers" {
					width = 8
				}
				responses := make([]crResponse2615, width)
				var wait, ready sync.WaitGroup
				start := make(chan struct{})
				ready.Add(width)
				for j := range responses {
					wait.Go(func() { ready.Done(); <-start; responses[j] = call(mode) })
				}
				ready.Wait()
				payload := crSource2615(caller() + "() { Old() }")
				firstAck.Store(0)
				cpu := platform.MarkProcessCPU()
				writeStart := time.Now()
				require.NoError(t, os.WriteFile(srcPath, payload, 0644))
				saved := time.Now()
				close(start)
				wait.Wait()
				observe := func(v crResponse2615) bool {
					if v.failed {
						r.Refused++
						if r.Refused == 1 {
							t.Logf("first refusal: %.300s", v.detail)
						}
						return false
					}
					if !v.current {
						r.Stale++
						if v.fresh {
							r.Unproved++
						}
						return false
					}
					if mode == "strict" && (!v.exact || !v.fresh) {
						r.Unproved++
						return false
					}
					r.Link = v.id
					return true
				}
				for _, v := range responses {
					if observe(v) {
						r.Readers = append(r.Readers, v.ms)
					}
				}
				for r.Link == "" && time.Since(saved) < 7*time.Second {
					time.Sleep(5 * time.Millisecond)
					observe(call(mode))
				}
				r.Correct = ms(time.Since(saved))
				used, ok := platform.MarkProcessCPU().Since(cpu)
				require.True(t, ok)
				r.CPU = ms(used)
				for firstAck.Load() == 0 && time.Since(saved) < time.Second {
					time.Sleep(time.Millisecond)
				}
				if at := firstAck.Load(); at != 0 {
					r.Ack = float64(at-writeStart.UnixNano()) / 1e6
				} else {
					r.Ack = -1
				}
				emit(r)
				require.NotEmpty(t, r.Link)
				require.Zero(t, r.Unproved)
			}
			if scenario == "indexed" {
				// Fixed burst, counted through native timer admissions, not OS syscalls.
				for round := 0; round < 3; round++ {
					initialStats := watcher.GateEventStats()
					before := armed.Load()
					beg := time.Now()
					for j := 0; j < 30; j++ {
						count++
						require.NoError(t, os.WriteFile(srcPath, crSource2615(caller()+"() { Old() }"), 0644))
						time.Sleep(5 * time.Millisecond)
					}
					writing := time.Since(beg)
					var v crResponse2615
					for time.Since(beg) < 7*time.Second {
						v = call(mode)
						if v.current {
							break
						}
						time.Sleep(5 * time.Millisecond)
					}
					require.True(t, v.current, v.detail)
					emit(gateRow{Mode: "burst", Before: initialStats, After: watcher.GateEventStats(), Save: round, Correct: ms(time.Since(beg)), Ack: ms(writing), Stale: int(armed.Load() - before), Link: v.id})
				}
			}
		})
	}
	if path := os.Getenv("GATE_OUT"); path != "" {
		data, err := json.Marshal(all)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(path, data, 0600))
	}
}
