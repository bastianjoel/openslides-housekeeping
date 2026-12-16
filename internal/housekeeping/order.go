package housekeeping

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/OpenSlides/openslides-housekeeping/internal/config"
	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
)

// RepoTier classifies a repository's position in the OpenSlides dependency
// chain so upstream changes (meta -> go -> services -> OpenSlides) are
// presented and executed before downstream ones.
func RepoTier(cfg *config.Config, repo string) int {
	if cfg == nil {
		cfg = config.Default()
	}
	switch repo {
	case cfg.MetaRepo:
		return 0
	case cfg.GoRepo:
		return 1
	case cfg.MainRepo:
		return 3
	default:
		return 2
	}
}

func pinKindOrder(kind PinKind) int {
	switch kind {
	case PinMeta:
		return 0
	case PinGoMeta:
		return 1
	case PinGo:
		return 2
	default:
		return 3
	}
}

// SortFeatureBranches orders feature branches by branch name, then dependency
// tier (meta -> go -> services -> main repo), then repository name.
func SortFeatureBranches(cfg *config.Config, branches []FeatureBranch) {
	sort.SliceStable(branches, func(i, j int) bool {
		if branches[i].Name != branches[j].Name {
			return branches[i].Name < branches[j].Name
		}
		ti, tj := RepoTier(cfg, branches[i].Repo), RepoTier(cfg, branches[j].Repo)
		if ti != tj {
			return ti < tj
		}
		return branches[i].Repo < branches[j].Repo
	})
}

// SortPinsForDetail returns a copy of pins ordered by dependency tier (putting
// openslides-go before service repos) and service name.
func SortPinsForDetail(cfg *config.Config, pins []Pin) []Pin {
	out := append([]Pin(nil), pins...)
	sort.SliceStable(out, func(i, j int) bool {
		ti, tj := RepoTier(cfg, out[i].Service), RepoTier(cfg, out[j].Service)
		if ti != tj {
			return ti < tj
		}
		return out[i].Service < out[j].Service
	})
	return out
}

// SortSyncItems orders sync items so upstream prerequisites (openslides-go
// meta pin, then service meta pins, then go/go+meta pins, then main repo)
// appear and run first.
func SortSyncItems(cfg *config.Config, items []SyncItem) {
	sort.SliceStable(items, func(i, j int) bool {
		ti, tj := RepoTier(cfg, items[i].Repo), RepoTier(cfg, items[j].Repo)
		if ti != tj {
			return ti < tj
		}
		ki, kj := pinKindOrder(items[i].Kind), pinKindOrder(items[j].Kind)
		if ki != kj {
			return ki < kj
		}
		return items[i].Repo < items[j].Repo
	})
}

// SortPRsByDependency orders update PRs by base branch group, then dependency
// tier (openslides-meta -> openslides-go -> services -> main repo), pin kind
// (meta first), repo name, and PR number.
func SortPRsByDependency(cfg *config.Config, entries []PRWithChecks) {
	sort.SliceStable(entries, func(i, j int) bool {
		bi, bj := BranchSortKey(entries[i].Info.BaseRef), BranchSortKey(entries[j].Info.BaseRef)
		if bi != bj {
			return bi < bj
		}
		ti, tj := RepoTier(cfg, entries[i].Info.Repo), RepoTier(cfg, entries[j].Info.Repo)
		if ti != tj {
			return ti < tj
		}
		ki := pinKindOrder(PRPinKind(entries[i].Info.HeadRef, entries[i].Info.Title))
		kj := pinKindOrder(PRPinKind(entries[j].Info.HeadRef, entries[j].Info.Title))
		if ki != kj {
			return ki < kj
		}
		if entries[i].Info.Repo != entries[j].Info.Repo {
			return entries[i].Info.Repo < entries[j].Info.Repo
		}
		return entries[i].Info.Number < entries[j].Info.Number
	})
}

// FeatureBehindForBranch returns all repos of branch that are behind main,
// sorted in dependency order. Non-feature branches always return nil.
func FeatureBehindForBranch(cfg *config.Config, branch string, features []FeatureBranch) []FeatureBranch {
	if cfg == nil {
		cfg = config.Default()
	}
	if branch == "" || !strings.HasPrefix(branch, cfg.FeaturePrefix) {
		return nil
	}
	var behind []FeatureBranch
	for _, fb := range features {
		if fb.Name == branch && !fb.UpToDate() {
			behind = append(behind, fb)
		}
	}
	SortFeatureBranches(cfg, behind)
	return behind
}

// FormatBehindRepos formats behind feature branch entries compactly for
// banners, confirmation prompts, and CLI notes.
func FormatBehindRepos(behind []FeatureBranch, limit int) string {
	if len(behind) == 0 {
		return ""
	}
	if limit <= 0 || limit > len(behind) {
		limit = len(behind)
	}
	parts := make([]string, 0, limit+1)
	for _, fb := range behind[:limit] {
		parts = append(parts, fmt.Sprintf("%s ↓%d", fb.Repo, fb.Behind))
	}
	if len(behind) > limit {
		parts = append(parts, fmt.Sprintf("+%d more", len(behind)-limit))
	}
	return strings.Join(parts, ", ")
}

// UpstreamBehindForUpdate returns upstream repos on the same feature branch
// that are still behind main and are NOT included in selected.
func UpstreamBehindForUpdate(cfg *config.Config, selected, all []FeatureBranch) []FeatureBranch {
	if cfg == nil {
		cfg = config.Default()
	}
	if len(selected) == 0 || len(all) == 0 {
		return nil
	}
	inBatch := make(map[string]bool, len(selected))
	maxTierByBranch := make(map[string]int)
	for _, fb := range selected {
		inBatch[fb.Key()] = true
		tier := RepoTier(cfg, fb.Repo)
		if cur, ok := maxTierByBranch[fb.Name]; !ok || tier > cur {
			maxTierByBranch[fb.Name] = tier
		}
	}
	seen := make(map[string]bool)
	var out []FeatureBranch
	for _, fb := range all {
		if fb.UpToDate() || inBatch[fb.Key()] || seen[fb.Key()] {
			continue
		}
		maxTier, ok := maxTierByBranch[fb.Name]
		if !ok {
			continue
		}
		if RepoTier(cfg, fb.Repo) < maxTier {
			seen[fb.Key()] = true
			out = append(out, fb)
		}
	}
	SortFeatureBranches(cfg, out)
	return out
}

// GoMetaStatusForBranch reports whether openslides-go's meta pin on this branch
// lags behind TargetMeta and returns any open PinMeta PR for openslides-go.
func GoMetaStatusForBranch(cfg *config.Config, report *BranchReport, openPRs []OpenUpdatePR) (lagging bool, openMetaPR *OpenUpdatePR) {
	if cfg == nil {
		cfg = config.Default()
	}
	for i := range openPRs {
		pr := openPRs[i]
		if pr.Repo == cfg.GoRepo && pr.Kind == PinMeta {
			cp := pr
			openMetaPR = &cp
			break
		}
	}
	if report != nil && report.TargetMeta != "" {
		for _, p := range report.MetaPins {
			if p.Service == cfg.GoRepo && !SHAEquals(p.SHA, report.TargetMeta) {
				lagging = true
				break
			}
		}
	}
	return lagging, openMetaPR
}

// PinOrderWarnings returns non-blocking ordering warnings before creating or
// updating pin PRs on branch.
func PinOrderWarnings(cfg *config.Config, branch string, items []SyncItem, report *BranchReport, openPRs []OpenUpdatePR, features []FeatureBranch) []string {
	if cfg == nil {
		cfg = config.Default()
	}
	var warnings []string
	if behind := FeatureBehindForBranch(cfg, branch, features); len(behind) > 0 {
		warnings = append(warnings, fmt.Sprintf(
			"%s is behind main (%s) — merge main into the feature branch first (Features) to avoid stale pins and go.mod conflicts.",
			branch, FormatBehindRepos(behind, 3)))
	}

	hasServiceGo, hasPlannedGoMeta := classifySyncItems(cfg, items)
	if !hasServiceGo {
		return warnings
	}
	lagging, openMetaPR := GoMetaStatusForBranch(cfg, report, openPRs)
	switch {
	case hasPlannedGoMeta:
		warnings = append(warnings, fmt.Sprintf(
			"%s (meta) and service go updates are planned together — create and merge %s's meta PR first so services pin the post-meta commit.",
			cfg.GoRepo, cfg.GoRepo))
	case openMetaPR != nil:
		warnings = append(warnings, fmt.Sprintf(
			"%s#%d (meta) is still open on %s — merge it before pinning services to %s.",
			cfg.GoRepo, openMetaPR.Number, branch, cfg.GoRepo))
	case lagging:
		warnings = append(warnings, fmt.Sprintf(
			"%s still pins an older meta commit on %s — update and merge %s's meta pin before pinning services to %s.",
			cfg.GoRepo, branch, cfg.GoRepo, cfg.GoRepo))
	}
	return warnings
}

func classifySyncItems(cfg *config.Config, items []SyncItem) (hasServiceGo, hasPlannedGoMeta bool) {
	for _, it := range items {
		if it.Action == ActionSkip {
			continue
		}
		if it.Repo == cfg.GoRepo && it.Kind == PinMeta {
			hasPlannedGoMeta = true
		}
		if it.Repo != cfg.GoRepo && it.Repo != cfg.MainRepo && (it.Kind == PinGo || it.Kind == PinGoMeta) {
			hasServiceGo = true
		}
	}
	return hasServiceGo, hasPlannedGoMeta
}

// PRMergeOrderWarnings returns non-blocking ordering warnings for merging the
// selected update PRs in light of allOpen PRs and feature branch behind-main state.
func PRMergeOrderWarnings(cfg *config.Config, targets, allOpen []PRWithChecks, features []FeatureBranch) []string {
	if cfg == nil {
		cfg = config.Default()
	}
	if len(targets) == 0 {
		return nil
	}
	if len(allOpen) == 0 {
		allOpen = targets
	}
	targetKeys := make(map[string]bool, len(targets))
	byBase := make(map[string][]PRWithChecks)
	var bases []string
	for _, t := range targets {
		targetKeys[prMapKey(t.Info.Repo, t.Info.Number)] = true
		if _, seen := byBase[t.Info.BaseRef]; !seen {
			bases = append(bases, t.Info.BaseRef)
		}
		byBase[t.Info.BaseRef] = append(byBase[t.Info.BaseRef], t)
	}

	var warnings []string
	for _, base := range bases {
		warnings = append(warnings, prBranchMergeWarnings(cfg, base, byBase[base], allOpen, targetKeys, features)...)
	}
	return warnings
}

func prBranchMergeWarnings(cfg *config.Config, base string, branchTargets, allOpen []PRWithChecks, targetKeys map[string]bool, features []FeatureBranch) []string {
	var warnings []string
	if behind := FeatureBehindForBranch(cfg, base, features); len(behind) > 0 {
		warnings = append(warnings, fmt.Sprintf(
			"%s is still behind main (%s) — merge main into %s in Features before merging pin PRs.",
			base, FormatBehindRepos(behind, 3), base))
	}

	var goMetaPR *PRWithChecks
	var openServicePR *PRWithChecks
	for i := range allOpen {
		pr := allOpen[i]
		if pr.Info.BaseRef != base {
			continue
		}
		if pr.Info.Repo == cfg.GoRepo && PRPinKind(pr.Info.HeadRef, pr.Info.Title) == PinMeta && goMetaPR == nil {
			cp := pr
			goMetaPR = &cp
		}
		if RepoTier(cfg, pr.Info.Repo) == 2 && !targetKeys[prMapKey(pr.Info.Repo, pr.Info.Number)] && openServicePR == nil {
			cp := pr
			openServicePR = &cp
		}
	}

	hasServiceGoTarget := false
	hasMainTarget := false
	for _, t := range branchTargets {
		kind := PRPinKind(t.Info.HeadRef, t.Info.Title)
		if RepoTier(cfg, t.Info.Repo) == 2 && (kind == PinGo || kind == PinGoMeta) {
			hasServiceGoTarget = true
		}
		if t.Info.Repo == cfg.MainRepo {
			hasMainTarget = true
		}
	}

	if goMetaPR != nil && hasServiceGoTarget {
		if targetKeys[prMapKey(goMetaPR.Info.Repo, goMetaPR.Info.Number)] {
			warnings = append(warnings, fmt.Sprintf(
				"%s#%d (meta) is in the same merge batch on %s — merging it advances %s, so service go PRs will need re-syncing afterwards.",
				cfg.GoRepo, goMetaPR.Info.Number, base, cfg.GoRepo))
		} else {
			warnings = append(warnings, fmt.Sprintf(
				"%s#%d (meta) is still open on %s — merge it before service %s PRs.",
				cfg.GoRepo, goMetaPR.Info.Number, base, cfg.GoRepo))
		}
	}
	if hasMainTarget && openServicePR != nil {
		warnings = append(warnings, fmt.Sprintf(
			"service update PRs remain open on %s (e.g. %s#%d) — merge service PRs before updating %s.",
			base, openServicePR.Info.Repo, openServicePR.Info.Number, cfg.MainRepo))
	}
	return warnings
}

func prMapKey(repo string, number int) string {
	return fmt.Sprintf("%s#%d", repo, number)
}

// WorkflowHintKind identifies the recommended next action for a branch.
type WorkflowHintKind int

const (
	HintNone WorkflowHintKind = iota
	HintUpdateFeature
	HintGoMetaFirst
	HintMergePRs
	HintCreatePRs
	HintAligned
)

// WorkflowHint describes the recommended next step for a branch.
type WorkflowHint struct {
	Kind WorkflowHintKind
	Text string
}

// BranchWorkflowHint computes the highest-priority workflow guidance for
// branch from its feature state, pin report, and open update PRs.
func BranchWorkflowHint(cfg *config.Config, branch string, report *BranchReport, openPRs []OpenUpdatePR, features []FeatureBranch) WorkflowHint {
	if cfg == nil {
		cfg = config.Default()
	}
	if behind := FeatureBehindForBranch(cfg, branch, features); len(behind) > 0 {
		return WorkflowHint{
			Kind: HintUpdateFeature,
			Text: fmt.Sprintf("Behind main in Features (%s) — update before pinning (F: Features)", FormatBehindRepos(behind, 2)),
		}
	}
	lagging, openMetaPR := GoMetaStatusForBranch(cfg, report, openPRs)
	if openMetaPR != nil && hasLaggingServiceGoPins(report) {
		return WorkflowHint{
			Kind: HintGoMetaFirst,
			Text: fmt.Sprintf("Step 1 in flight: merge %s#%d (meta) in PRs (1) before pinning service go pins", cfg.GoRepo, openMetaPR.Number),
		}
	}
	if lagging {
		return WorkflowHint{
			Kind: HintGoMetaFirst,
			Text: fmt.Sprintf("Step 1: update %s's meta pin first, merge it, then sync service go pins", cfg.GoRepo),
		}
	}
	if len(openPRs) > 0 {
		ready := 0
		for _, pr := range openPRs {
			if pr.Checks != nil && pr.Checks.State == ghserv.CheckSuccess {
				ready++
			}
		}
		if ready > 0 {
			return WorkflowHint{
				Kind: HintMergePRs,
				Text: fmt.Sprintf("%d open PR%s ready — review & merge in PRs (1)", ready, pluralWord(ready)),
			}
		}
		return WorkflowHint{
			Kind: HintMergePRs,
			Text: fmt.Sprintf("%d update PR%s in flight — track in PRs (1)", len(openPRs), pluralWord(len(openPRs))),
		}
	}
	if report != nil && !report.OK() {
		return WorkflowHint{
			Kind: HintCreatePRs,
			Text: "Pins diverge — press P to create update PRs (or S for Sync)",
		}
	}
	if report != nil && report.OK() {
		return WorkflowHint{Kind: HintAligned}
	}
	return WorkflowHint{}
}

func hasLaggingServiceGoPins(report *BranchReport) bool {
	if report == nil || report.TargetGo == "" {
		return false
	}
	for _, p := range report.GoPins {
		if !SHAEquals(p.SHA, report.TargetGo) {
			return true
		}
	}
	return false
}

func pluralWord(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// FeatureBranchesForBranch inspects a single feature branch across the main repo
// and its submodules, returning the repositories where it exists sorted in
// dependency order. Non-feature branches return nil.
func (e *Engine) FeatureBranchesForBranch(ctx context.Context, branch string) ([]FeatureBranch, error) {
	if branch == "" || !strings.HasPrefix(branch, e.cfg.FeaturePrefix) {
		return nil, nil
	}
	repos, err := e.ScanRepos(ctx, mainBranch)
	if err != nil {
		repos = []string{e.cfg.MainRepo}
	}
	var (
		mu         sync.Mutex
		candidates []featureCandidate
	)
	forEachBounded(repos, 6, func(_ int, repo string) {
		all, err := e.gh.Branches(ctx, repo)
		if err != nil {
			return
		}
		if slices.Contains(all, branch) {
			mu.Lock()
			candidates = append(candidates, featureCandidate{repo: repo, name: branch})
			mu.Unlock()
		}
	})
	if len(candidates) == 0 {
		return nil, nil
	}
	out, err := e.inspectFeatureBranches(ctx, candidates)
	if err != nil {
		return nil, err
	}
	SortFeatureBranches(e.cfg, out)
	return out, nil
}
