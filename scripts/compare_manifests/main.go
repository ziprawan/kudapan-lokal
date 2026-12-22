package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"kudapan_lokal/internal/manifestdb"
	"kudapan_lokal/internal/masterdb"
)

const maxManifestBytes = 64 * 1024 * 1024

type stateFile struct {
	LastResVer string `json:"last_res_ver"`
}

type saveDataFile struct {
	ResVer string `json:"res_ver"`
}

type entryKey struct {
	ManifestType string
	Name         string
}

type platformData struct {
	Name       string
	Categories map[string]masterdb.ManifestEntry // manifest_type -> pointer entry
	ByType     map[string][]masterdb.ManifestEntry
	ByKey      map[entryKey]masterdb.ManifestEntry
	TotalRows  int
	TotalBytes int64
}

type flagDef struct {
	Bit  uint32
	Name string
}

var bundleGroupFlags = []flagDef{
	{manifestdb.GroupDeleteOnLogin, "DeleteOnLogin"},
	{manifestdb.GroupDownloadLogin, "DownloadLogin"},
	{manifestdb.GroupTutorial, "Tutorial"},
	{manifestdb.GroupHomeLogin, "HomeLogin"},
	{manifestdb.GroupRequiredTutorialStart, "RequiredTutorialStart"},
	{manifestdb.GroupDelayRelease, "DelayRelease"},
	{manifestdb.GroupRealFanfare, "RealFanfare"},
	{manifestdb.GroupWithRealFanfare, "WithRealFanfare"},
	{manifestdb.GroupDataManagementTarget, "DataManagementTarget"},
	{manifestdb.GroupDeleteOnLoginWithConditionStory, "DeleteOnLoginWithConditionStory"},
	{manifestdb.GroupDeleteOnLoginWithConditionEvent, "DeleteOnLoginWithConditionEvent"},
	{manifestdb.GroupDeleteOnLoginWithConditionLive, "DeleteOnLoginWithConditionLive"},
	{manifestdb.GroupDeleteOnLoginWithConditionRace, "DeleteOnLoginWithConditionRace"},
	{manifestdb.GroupDeleteOnLoginWithConditionOthers, "DeleteOnLoginWithConditionOthers"},
}

func formatBundleGroup(v uint32) string {
	if v == 0 {
		return "0 (None)"
	}
	var names []string
	rem := v
	for _, f := range bundleGroupFlags {
		if v&f.Bit != 0 {
			names = append(names, f.Name)
			rem &^= f.Bit
		}
	}
	if rem != 0 {
		names = append(names, fmt.Sprintf("Unknown(0x%X)", rem))
	}
	return fmt.Sprintf("%d (%s)", v, strings.Join(names, "|"))
}

func resolveResVer(flagVal string) (string, error) {
	if s := strings.TrimSpace(flagVal); s != "" {
		return s, nil
	}
	if b, err := os.ReadFile("data/state.json"); err == nil {
		// Support unified multi-server state.json ("en": {"last_res_ver": ..., "client": {"res_ver": ...}}).
		var nested struct {
			EN struct {
				LastResVer string `json:"last_res_ver"`
				Client     struct {
					ResVer string `json:"res_ver"`
				} `json:"client"`
			} `json:"en"`
		}
		if json.Unmarshal(b, &nested) == nil {
			if s := strings.TrimSpace(nested.EN.LastResVer); s != "" {
				return s, nil
			}
			if s := strings.TrimSpace(nested.EN.Client.ResVer); s != "" {
				return s, nil
			}
		}
		// Fallback to legacy flat state.json.
		var sf stateFile
		if json.Unmarshal(b, &sf) == nil && strings.TrimSpace(sf.LastResVer) != "" {
			return strings.TrimSpace(sf.LastResVer), nil
		}
	}
	if b, err := os.ReadFile("savedata.json"); err == nil {
		var sd saveDataFile
		if json.Unmarshal(b, &sd) == nil && strings.TrimSpace(sd.ResVer) != "" {
			return strings.TrimSpace(sd.ResVer), nil
		}
	}
	return "", fmt.Errorf("could not determine RES-VER from -res-ver, data/state.json, or savedata.json")
}

func normalizeCDN(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return masterdb.DefaultCDNBaseURL
	}
	if !strings.HasSuffix(s, "/") {
		s += "/"
	}
	return s
}

func fetchManifest(ctx context.Context, hc *http.Client, url string) ([]masterdb.ManifestEntry, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxManifestBytes+1))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body[:min(len(body), 256)])))
	}
	if len(body) > maxManifestBytes {
		return nil, fmt.Errorf("manifest exceeds %d bytes", maxManifestBytes)
	}
	raw, err := masterdb.DecompressMaybeLZ4(body)
	if err != nil {
		return nil, err
	}
	return masterdb.DecodeManifest(raw)
}

func manifestURL(cdnBase, hash string) string {
	return fmt.Sprintf("%sresources/Manifest/%s/%s", cdnBase, hash[:2], hash)
}

type downloadMetrics struct {
	AllFiles       int
	AllBytes       int64
	FirstTimeFiles int
	FirstTimeBytes int64
	FullFiles      int
	FullBytes      int64
}

func computeDownloadMetrics(pd *platformData) downloadMetrics {
	type row struct {
		manifestType string
		entry        masterdb.ManifestEntry
	}
	all := make([]row, 0, pd.TotalRows)
	for mType, entries := range pd.ByType {
		for _, e := range entries {
			all = append(all, row{manifestType: mType, entry: e})
		}
	}

	byName := make(map[string][]int, len(all))
	fullFlags := make([]bool, len(all))
	firstTimeFlags := make([]bool, len(all))
	var stack []int

	for i, r := range all {
		byName[r.entry.Name] = append(byName[r.entry.Name], i)
		if (r.entry.BundleGroup & manifestdb.GroupExcludedFromDownload) == 0 {
			fullFlags[i] = true
			if (r.entry.BundleGroup&manifestdb.GroupDownloadLogin) != 0 || r.manifestType == "master" {
				stack = append(stack, i)
			}
		}
	}

	for len(stack) > 0 {
		idx := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if firstTimeFlags[idx] || !fullFlags[idx] {
			continue
		}
		firstTimeFlags[idx] = true
		deps := all[idx].entry.Dependencies
		if deps == "" {
			continue
		}
		for _, dep := range strings.Split(deps, ";") {
			if dep == "" {
				continue
			}
			for _, depIdx := range byName[dep] {
				if !firstTimeFlags[depIdx] && fullFlags[depIdx] {
					stack = append(stack, depIdx)
				}
			}
		}
	}

	var m downloadMetrics
	for i, r := range all {
		m.AllFiles++
		m.AllBytes += r.entry.Length
		if fullFlags[i] {
			m.FullFiles++
			m.FullBytes += r.entry.Length
		}
		if firstTimeFlags[i] {
			m.FirstTimeFiles++
			m.FirstTimeBytes += r.entry.Length
		}
	}
	return m
}

func main() {
	resVerFlag := flag.String("res-ver", "", "Resource version (defaults to data/state.json or savedata.json)")
	cdnBaseFlag := flag.String("cdn-base", masterdb.DefaultCDNBaseURL, "CDN base URL")
	concurrency := flag.Int("concurrency", 8, "Concurrent manifest downloads")
	samples := flag.Int("samples", 20, "Max sample differing entries to print")
	flag.Parse()

	resVer, err := resolveResVer(*resVerFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	cdnBase := normalizeCDN(*cdnBaseFlag)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	hc := &http.Client{Timeout: 60 * time.Second}

	rootURL := fmt.Sprintf("%s%s/manifests/manifestdat/root.manifest.bsv", cdnBase, resVer)
	fmt.Printf("RES-VER: %s\n", resVer)
	fmt.Printf("Root manifest: %s\n\n", rootURL)

	rootEntries, err := fetchManifest(ctx, hc, rootURL)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fetch root manifest: %v\n", err)
		os.Exit(1)
	}

	fmt.Println("=== 1. Root Manifest Entries ===")
	for _, e := range rootEntries {
		h := masterdb.CalHName(e.Checksum, e.Length, e.Name)
		fmt.Printf("  %-15s length=%-8d checksum=%-20d hash=%s\n", e.Name, e.Length, e.Checksum, h)
	}
	fmt.Println()

	targetNames := []string{"Windows", "Android", "iOS"}
	platforms := make([]*platformData, 0, len(targetNames))
	platformMap := make(map[string]*platformData, len(targetNames))

	for _, want := range targetNames {
		var matched *masterdb.ManifestEntry
		for i := range rootEntries {
			if strings.EqualFold(rootEntries[i].Name, want) {
				matched = &rootEntries[i]
				break
			}
		}
		if matched == nil {
			fmt.Fprintf(os.Stderr, "platform %q not found in root.manifest.bsv\n", want)
			os.Exit(1)
		}
		pHash := masterdb.CalHName(matched.Checksum, matched.Length, matched.Name)
		catEntries, err := fetchManifest(ctx, hc, manifestURL(cdnBase, pHash))
		if err != nil {
			fmt.Fprintf(os.Stderr, "fetch %s manifest: %v\n", matched.Name, err)
			os.Exit(1)
		}
		pd := &platformData{
			Name:       matched.Name,
			Categories: make(map[string]masterdb.ManifestEntry, len(catEntries)),
			ByType:     make(map[string][]masterdb.ManifestEntry, len(catEntries)),
			ByKey:      make(map[entryKey]masterdb.ManifestEntry),
		}
		for _, c := range catEntries {
			pd.Categories[c.Name] = c
		}
		platforms = append(platforms, pd)
		platformMap[want] = pd
	}

	// Collect all unique sub-manifest hashes to fetch once.
	type fetchJob struct {
		Hash string
		Name string
	}
	uniqueHashes := make(map[string]fetchJob)
	allCatSet := make(map[string]struct{})
	for _, pd := range platforms {
		for name, c := range pd.Categories {
			allCatSet[name] = struct{}{}
			h := masterdb.CalHName(c.Checksum, c.Length, c.Name)
			uniqueHashes[h] = fetchJob{Hash: h, Name: name}
		}
	}

	var allCats []string
	for name := range allCatSet {
		allCats = append(allCats, name)
	}
	sort.Strings(allCats)

	fmt.Printf("=== 2. Platform Category Manifests (%d distinct manifest_types) ===\n", len(allCats))
	sameHashAll3 := 0
	diffHashCats := 0
	missingCatCount := 0
	fmt.Printf("  %-22s %-10s %-10s %-10s %s\n", "manifest_type", "Windows", "Android", "iOS", "Pointer Hash Comparison")
	for _, cat := range allCats {
		var hashes [3]string
		var present [3]bool
		for i, pd := range platforms {
			if c, ok := pd.Categories[cat]; ok {
				present[i] = true
				hashes[i] = masterdb.CalHName(c.Checksum, c.Length, c.Name)
			}
		}
		status := ""
		if !present[0] || !present[1] || !present[2] {
			missingCatCount++
			status = "MISSING ON SOME PLATFORM(S)"
		} else if hashes[0] == hashes[1] && hashes[1] == hashes[2] {
			sameHashAll3++
			status = "IDENTICAL (all 3)"
		} else {
			diffHashCats++
			switch {
			case hashes[0] == hashes[1]:
				status = "Win==And != iOS"
			case hashes[0] == hashes[2]:
				status = "Win==iOS != And"
			case hashes[1] == hashes[2]:
				status = "And==iOS != Win"
			default:
				status = "ALL 3 DIFFERENT"
			}
		}
		col := func(i int) string {
			if !present[i] {
				return "-"
			}
			return hashes[i][:8]
		}
		fmt.Printf("  %-22s %-10s %-10s %-10s %s\n", cat, col(0), col(1), col(2), status)
	}
	fmt.Printf("Summary: %d identical across all 3, %d differ by hash, %d missing on >=1 platform\n",
		sameHashAll3, diffHashCats, missingCatCount)
	fmt.Printf("Fetching %d unique sub-manifest files (concurrency=%d)...\n\n", len(uniqueHashes), *concurrency)

	jobs := make([]fetchJob, 0, len(uniqueHashes))
	for _, j := range uniqueHashes {
		jobs = append(jobs, j)
	}

	fetched := make(map[string][]masterdb.ManifestEntry, len(jobs))
	var mu sync.Mutex
	var firstErr error
	ch := make(chan fetchJob, len(jobs))
	for _, j := range jobs {
		ch <- j
	}
	close(ch)

	workers := *concurrency
	if workers <= 0 {
		workers = 8
	}
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range ch {
				entries, err := fetchManifest(ctx, hc, manifestURL(cdnBase, j.Hash))
				mu.Lock()
				if err != nil && firstErr == nil {
					firstErr = fmt.Errorf("fetch %s (%s): %w", j.Name, j.Hash, err)
				} else if err == nil {
					fetched[j.Hash] = entries
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", firstErr)
		os.Exit(1)
	}

	for _, pd := range platforms {
		for cat, c := range pd.Categories {
			h := masterdb.CalHName(c.Checksum, c.Length, c.Name)
			entries := fetched[h]
			pd.ByType[cat] = entries
			for _, e := range entries {
				pd.ByKey[entryKey{ManifestType: cat, Name: e.Name}] = e
				pd.TotalRows++
				pd.TotalBytes += e.Length
			}
		}
	}

	win, and, ios := platformMap["Windows"], platformMap["Android"], platformMap["iOS"]

	// Union of all (manifest_type, name) keys.
	allKeysMap := make(map[entryKey]struct{}, len(win.ByKey))
	for _, pd := range platforms {
		for k := range pd.ByKey {
			allKeysMap[k] = struct{}{}
		}
	}
	allKeys := make([]entryKey, 0, len(allKeysMap))
	for k := range allKeysMap {
		allKeys = append(allKeys, k)
	}
	sort.Slice(allKeys, func(i, j int) bool {
		if allKeys[i].ManifestType != allKeys[j].ManifestType {
			return allKeys[i].ManifestType < allKeys[j].ManifestType
		}
		return allKeys[i].Name < allKeys[j].Name
	})

	// Presence and field comparisons.
	presenceCounts := make(map[string]int)
	presenceSamples := make(map[string][]entryKey)

	var (
		sharedAll3           int
		bgAllSame            int
		bgDiffCount          int
		bgWinNeAnd           int
		bgWinNeIOS           int
		bgAndNeIOS           int
		depsDiffCount        int
		assetKindDiffCount   int
		lengthDiffCount      int
		checksumDiffCount    int
		encKeyDiffCount      int
	)

	type bgPattern struct {
		Win uint32
		And uint32
		IOS uint32
	}
	bgDiffPatterns := make(map[bgPattern]int)
	type perTypeDiff struct {
		SharedAll3 int
		BGDiff     int
		WinOnly    int
		AndOnly    int
		IOSOnly    int
		OtherMiss  int
	}
	perType := make(map[string]*perTypeDiff)
	getTypeStat := func(mt string) *perTypeDiff {
		st := perType[mt]
		if st == nil {
			st = &perTypeDiff{}
			perType[mt] = st
		}
		return st
	}

	type diffSample struct {
		Key entryKey
		Win masterdb.ManifestEntry
		And masterdb.ManifestEntry
		IOS masterdb.ManifestEntry
	}
	var bgDiffSamples []diffSample
	var depsDiffSamples []diffSample
	var kindDiffSamples []diffSample

	// Also track pairwise comparisons (even when 3rd platform lacks the entry).
	var (
		pairWinAndShared, pairWinAndBGDiff int
		pairWinIOSShared, pairWinIOSBGDiff int
		pairAndIOSShared, pairAndIOSBGDiff int
	)

	for _, k := range allKeys {
		we, wOK := win.ByKey[k]
		ae, aOK := and.ByKey[k]
		ie, iOK := ios.ByKey[k]

		var maskParts []string
		if wOK {
			maskParts = append(maskParts, "Win")
		}
		if aOK {
			maskParts = append(maskParts, "And")
		}
		if iOK {
			maskParts = append(maskParts, "iOS")
		}
		mask := strings.Join(maskParts, "+")
		presenceCounts[mask]++
		if len(presenceSamples[mask]) < 10 {
			presenceSamples[mask] = append(presenceSamples[mask], k)
		}

		if wOK && aOK {
			pairWinAndShared++
			if we.BundleGroup != ae.BundleGroup {
				pairWinAndBGDiff++
			}
		}
		if wOK && iOK {
			pairWinIOSShared++
			if we.BundleGroup != ie.BundleGroup {
				pairWinIOSBGDiff++
			}
		}
		if aOK && iOK {
			pairAndIOSShared++
			if ae.BundleGroup != ie.BundleGroup {
				pairAndIOSBGDiff++
			}
		}

		ts := getTypeStat(k.ManifestType)
		if !(wOK && aOK && iOK) {
			switch mask {
			case "Win":
				ts.WinOnly++
			case "And":
				ts.AndOnly++
			case "iOS":
				ts.IOSOnly++
			default:
				ts.OtherMiss++
			}
			continue
		}

		sharedAll3++
		ts.SharedAll3++

		if we.BundleGroup == ae.BundleGroup && ae.BundleGroup == ie.BundleGroup {
			bgAllSame++
		} else {
			bgDiffCount++
			ts.BGDiff++
			if we.BundleGroup != ae.BundleGroup {
				bgWinNeAnd++
			}
			if we.BundleGroup != ie.BundleGroup {
				bgWinNeIOS++
			}
			if ae.BundleGroup != ie.BundleGroup {
				bgAndNeIOS++
			}
			bgDiffPatterns[bgPattern{Win: we.BundleGroup, And: ae.BundleGroup, IOS: ie.BundleGroup}]++
			if len(bgDiffSamples) < *samples {
				bgDiffSamples = append(bgDiffSamples, diffSample{Key: k, Win: we, And: ae, IOS: ie})
			}
		}

		if we.Dependencies != ae.Dependencies || ae.Dependencies != ie.Dependencies {
			depsDiffCount++
			if len(depsDiffSamples) < 10 {
				depsDiffSamples = append(depsDiffSamples, diffSample{Key: k, Win: we, And: ae, IOS: ie})
			}
		}
		if we.AssetKind != ae.AssetKind || ae.AssetKind != ie.AssetKind {
			assetKindDiffCount++
			if len(kindDiffSamples) < 10 {
				kindDiffSamples = append(kindDiffSamples, diffSample{Key: k, Win: we, And: ae, IOS: ie})
			}
		}
		if we.Length != ae.Length || ae.Length != ie.Length {
			lengthDiffCount++
		}
		if we.Checksum != ae.Checksum || ae.Checksum != ie.Checksum {
			checksumDiffCount++
		}
		if we.EncryptionKey != ae.EncryptionKey || ae.EncryptionKey != ie.EncryptionKey {
			encKeyDiffCount++
		}
	}

	fmt.Println("=== 3. Entry Presence Across Platforms (by manifest_type + name) ===")
	for _, pd := range platforms {
		fmt.Printf("  %-8s total_rows=%-10s total_size=%s\n",
			pd.Name, manifestdb.FormatCount(pd.TotalRows), manifestdb.FormatBinarySize(pd.TotalBytes))
	}
	fmt.Printf("  Union of (manifest_type, name): %s\n\n", manifestdb.FormatCount(len(allKeys)))

	var masks []string
	for m := range presenceCounts {
		masks = append(masks, m)
	}
	sort.Strings(masks)
	for _, m := range masks {
		fmt.Printf("  %-12s : %s entries\n", m, manifestdb.FormatCount(presenceCounts[m]))
		if m != "Win+And+iOS" {
			for _, sk := range presenceSamples[m] {
				var info []string
				if e, ok := win.ByKey[sk]; ok {
					info = append(info, fmt.Sprintf("Win:bg=%s", formatBundleGroup(e.BundleGroup)))
				}
				if e, ok := and.ByKey[sk]; ok {
					info = append(info, fmt.Sprintf("And:bg=%s", formatBundleGroup(e.BundleGroup)))
				}
				if e, ok := ios.ByKey[sk]; ok {
					info = append(info, fmt.Sprintf("iOS:bg=%s", formatBundleGroup(e.BundleGroup)))
				}
				fmt.Printf("      sample: [%s] %s (%s)\n", sk.ManifestType, sk.Name, strings.Join(info, ", "))
			}
		}
	}
	fmt.Println()

	fmt.Println("=== 4. Field Comparison on Entries Shared Across All 3 Platforms ===")
	fmt.Printf("  Shared in Win+And+iOS : %s\n", manifestdb.FormatCount(sharedAll3))
	fmt.Printf("  bundle_group IDENTICAL: %s (%.6f%%)\n", manifestdb.FormatCount(bgAllSame), pct(bgAllSame, sharedAll3))
	fmt.Printf("  bundle_group DIFFER   : %s (Win!=And: %d, Win!=iOS: %d, And!=iOS: %d)\n",
		manifestdb.FormatCount(bgDiffCount), bgWinNeAnd, bgWinNeIOS, bgAndNeIOS)
	fmt.Printf("  Pairwise bundle_group diffs (all shared pairs):\n")
	fmt.Printf("    Win vs And : %d diffs / %s shared\n", pairWinAndBGDiff, manifestdb.FormatCount(pairWinAndShared))
	fmt.Printf("    Win vs iOS : %d diffs / %s shared\n", pairWinIOSBGDiff, manifestdb.FormatCount(pairWinIOSShared))
	fmt.Printf("    And vs iOS : %d diffs / %s shared\n", pairAndIOSBGDiff, manifestdb.FormatCount(pairAndIOSShared))
	fmt.Printf("  dependencies DIFFER   : %s\n", manifestdb.FormatCount(depsDiffCount))
	fmt.Printf("  asset_kind DIFFER     : %s\n", manifestdb.FormatCount(assetKindDiffCount))
	fmt.Printf("  length DIFFER         : %s\n", manifestdb.FormatCount(lengthDiffCount))
	fmt.Printf("  checksum DIFFER       : %s\n", manifestdb.FormatCount(checksumDiffCount))
	fmt.Printf("  encryption_key DIFFER : %s\n", manifestdb.FormatCount(encKeyDiffCount))
	fmt.Println()

	if len(bgDiffPatterns) > 0 {
		fmt.Println("=== 5. bundle_group Difference Patterns (Win -> And -> iOS) ===")
		type patCount struct {
			P bgPattern
			N int
		}
		var pcs []patCount
		for p, n := range bgDiffPatterns {
			pcs = append(pcs, patCount{P: p, N: n})
		}
		sort.Slice(pcs, func(i, j int) bool {
			if pcs[i].N != pcs[j].N {
				return pcs[i].N > pcs[j].N
			}
			return pcs[i].P.Win < pcs[j].P.Win
		})
		for _, pc := range pcs {
			fmt.Printf("  %6d entries: Win=%s | And=%s | iOS=%s\n",
				pc.N, formatBundleGroup(pc.P.Win), formatBundleGroup(pc.P.And), formatBundleGroup(pc.P.IOS))
		}
		fmt.Println()

		fmt.Printf("=== 6. Sample bundle_group Differing Entries (up to %d) ===\n", *samples)
		for _, s := range bgDiffSamples {
			fmt.Printf("  [%s] %s\n", s.Key.ManifestType, s.Key.Name)
			fmt.Printf("      Win: bg=%s, len=%d, kind=%d\n", formatBundleGroup(s.Win.BundleGroup), s.Win.Length, s.Win.AssetKind)
			fmt.Printf("      And: bg=%s, len=%d, kind=%d\n", formatBundleGroup(s.And.BundleGroup), s.And.Length, s.And.AssetKind)
			fmt.Printf("      iOS: bg=%s, len=%d, kind=%d\n", formatBundleGroup(s.IOS.BundleGroup), s.IOS.Length, s.IOS.AssetKind)
		}
		fmt.Println()
	}

	if len(depsDiffSamples) > 0 {
		fmt.Println("=== Sample dependencies Differing Entries (up to 10) ===")
		for _, s := range depsDiffSamples {
			fmt.Printf("  [%s] %s\n", s.Key.ManifestType, s.Key.Name)
			fmt.Printf("      Win deps: %q\n", truncate(s.Win.Dependencies, 120))
			fmt.Printf("      And deps: %q\n", truncate(s.And.Dependencies, 120))
			fmt.Printf("      iOS deps: %q\n", truncate(s.IOS.Dependencies, 120))
		}
		fmt.Println()
	}

	if len(kindDiffSamples) > 0 {
		fmt.Println("=== Sample asset_kind Differing Entries (up to 10) ===")
		for _, s := range kindDiffSamples {
			fmt.Printf("  [%s] %s (Win=%d, And=%d, iOS=%d)\n",
				s.Key.ManifestType, s.Key.Name, s.Win.AssetKind, s.And.AssetKind, s.IOS.AssetKind)
		}
		fmt.Println()
	}

	fmt.Println("=== 7. Per-manifest_type Breakdown (diffs / platform-specific rows) ===")
	fmt.Printf("  %-22s %10s %10s %10s %10s %10s %10s\n",
		"manifest_type", "shared_3", "bg_diff", "win_only", "and_only", "ios_only", "other_miss")
	for _, cat := range allCats {
		st := perType[cat]
		if st == nil {
			continue
		}
		if st.BGDiff > 0 || st.WinOnly > 0 || st.AndOnly > 0 || st.IOSOnly > 0 || st.OtherMiss > 0 {
			fmt.Printf("  %-22s %10d %10d %10d %10d %10d %10d\n",
				cat, st.SharedAll3, st.BGDiff, st.WinOnly, st.AndOnly, st.IOSOnly, st.OtherMiss)
		}
	}
	fmt.Println()

	fmt.Println("=== 8. Distinct bundle_group Value Distribution Across Platforms ===")
	bgSet := make(map[uint32]struct{})
	bgCounts := make([]map[uint32]int, 3)
	bgBytes := make([]map[uint32]int64, 3)
	for i, pd := range platforms {
		bgCounts[i] = make(map[uint32]int)
		bgBytes[i] = make(map[uint32]int64)
		for _, e := range pd.ByKey {
			bgSet[e.BundleGroup] = struct{}{}
			bgCounts[i][e.BundleGroup]++
			bgBytes[i][e.BundleGroup] += e.Length
		}
	}
	var bgVals []uint32
	for v := range bgSet {
		bgVals = append(bgVals, v)
	}
	sort.Slice(bgVals, func(i, j int) bool { return bgVals[i] < bgVals[j] })
	fmt.Printf("  %-10s %10s %10s %10s   %s\n", "value", "Win_cnt", "And_cnt", "iOS_cnt", "flags")
	for _, v := range bgVals {
		marker := ""
		if bgCounts[0][v] != bgCounts[1][v] || bgCounts[1][v] != bgCounts[2][v] {
			marker = " *"
		}
		fmt.Printf("  %-10d %10d %10d %10d   %s%s\n",
			v, bgCounts[0][v], bgCounts[1][v], bgCounts[2][v], formatBundleGroup(v), marker)
	}
	fmt.Println()

	fmt.Println("=== 9. Download Size Breakdown by Platform (using manifestdb rules) ===")
	fmt.Printf("  %-10s %20s %20s %20s\n", "Platform", "First-time Download", "Full Download", "All Entries")
	for _, pd := range platforms {
		m := computeDownloadMetrics(pd)
		fmt.Printf("  %-10s %10s (%6d) %10s (%6d) %10s (%6d)\n",
			pd.Name,
			manifestdb.FormatBinarySize(m.FirstTimeBytes), m.FirstTimeFiles,
			manifestdb.FormatBinarySize(m.FullBytes), m.FullFiles,
			manifestdb.FormatBinarySize(m.AllBytes), m.AllFiles,
		)
	}
}

func pct(a, b int) float64 {
	if b == 0 {
		return 100
	}
	return float64(a) * 100.0 / float64(b)
}

func truncate(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "..."
}
