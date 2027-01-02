//go:build !gortex_mcp_sharded || gortex_mcp_shard1

package mcp

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/zzet/gortex/internal/graph/store_sqlite"
	"github.com/zzet/gortex/internal/graphview"
)

// A commit selector must never search the canonical checkout.
func TestSearchTextScansOnlyTheSelectedCommit(t *testing.T) {
	stack := newRefStack(t)
	stack.awaitRefViewReady(t, graphview.SelectorCommit, stack.featureCommit)

	stack.dirty(t, "edit.go", "package repo\nfunc Dirty() {}\n")
	for _, sel := range []map[string]any{
		refSelector("commit", stack.featureCommit),
		refSelector("git_commit", stack.featureCommit[:8]),
	} {
		res, err := stack.call(t, "search_text", sel, map[string]any{"query": "func ", "path": "edit.go", "limit": 1}, stack.srv.handleSearchText)
		require.NoError(t, err)
		require.False(t, res.IsError, viewResultText(t, res))
		require.Equal(t, []string{"repo/edit.go"}, searchTextMatchPaths(t, res))
		require.Contains(t, viewResultText(t, res), "func New")
		require.NotContains(t, viewResultText(t, res), "Dirty")
		obj := refResultObject(t, res)
		require.Equal(t, true, obj["incomplete"])
		require.Equal(t, false, obj["count_is_exact"])
		rider := resultFreshness(t, res)
		require.Equal(t, true, rider["exact"])
		require.Equal(t, map[string]any{"read.file": "available", "search.text": "bounded_literal"}, rider["git_operations"])
		require.Equal(t, stack.featureCommit, rider["resolved_commit"])
		require.Equal(t, stack.featureTree, rider["resolved_tree"])
		require.NotContains(t, rider, "resolved_ref")
	}
	for _, args := range []map[string]any{
		{"query": "func Keeper", "regexp": true},
		{"query": "func Keeper", requireCompleteArgName: true},
		{"query": "func Keeper", requiredCapabilitiesArgName: "search.text"},
	} {
		res, err := stack.call(t, "search_text", refSelector("commit", stack.featureCommit), args, stack.srv.handleSearchText)
		require.NoError(t, err)
		assertNamesTextCapability(t, res)
	}

	// The canonical checkout really does hold the query.
	plain, err := stack.call(t, "search_text", nil,
		map[string]any{"query": "func Keeper"}, stack.srv.handleSearchText)
	if err != nil {
		t.Fatalf("search the canonical checkout: %v", err)
	}
	if plain.IsError {
		t.Fatalf("the base search failed: %s", viewResultText(t, plain))
	}
	if paths := searchTextMatchPaths(t, plain); len(paths) != 1 || paths[0] != "repo/keep.go" {
		t.Fatalf("the base search answered %v, want repo/keep.go", paths)
	}
	if rider := resultFreshness(t, plain); rider != nil {
		t.Errorf("a base search_text answer carries a view rider: %v", rider)
	}
}

// A bounded scan cannot satisfy a request for the trigram index.
func TestSearchTextRefusalIsTheCapabilityEvaluationsRefusal(t *testing.T) {
	stack := newRefStack(t)
	stack.awaitRefViewReady(t, graphview.SelectorGitRef, "refs/heads/feature")

	required, err := stack.call(t, "search_text", refSelector("git_ref", "refs/heads/feature"),
		map[string]any{"query": "func Keeper", requireCompleteArgName: true}, stack.srv.handleSearchText)
	if err != nil {
		t.Fatalf("search with a required capability: %v", err)
	}
	assertNamesTextCapability(t, required)
}

// TestSearchTextRefusesARoutedViewNothingIndexes pins the other half of the
// same rule: a routed checkout whose working copy has no searcher is refused
// too. Falling through would answer out of the canonical checkout, which is a
// different working tree.
func TestSearchTextRefusesARoutedViewNothingIndexes(t *testing.T) {
	stack := newViewStack(t)
	// The view declares the capability the way a coordinator's generation
	// does; what it lacks is the coordinator holding the checkout.
	stack.declareProducer(t, stack.dirty, graphview.CapSearchText, store_sqlite.ProducerStateComplete)

	res, err := stack.callHandler(t, stack.worktreeRoot, "search_text",
		map[string]any{"query": "func Keeper"}, stack.srv.handleSearchText)
	if err != nil {
		t.Fatalf("search through the routed view: %v", err)
	}
	assertNamesTextCapability(t, res)

	// The control: the same query against the base corpus answers, so the
	// refusal is the view's and not the query's.
	plain, err := stack.callHandler(t, stack.repoRoot, "search_text",
		map[string]any{"query": "func Keeper"}, stack.srv.handleSearchText)
	if err != nil {
		t.Fatalf("search the canonical checkout: %v", err)
	}
	if paths := searchTextMatchPaths(t, plain); len(paths) == 0 {
		t.Fatalf("the base search answered nothing: %s", viewResultText(t, plain))
	}
}
