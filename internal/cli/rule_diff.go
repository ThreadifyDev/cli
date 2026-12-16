package cli

import (
	"fmt"
	"sort"
	"strings"
)

type ruleDiffSummary struct {
	RulesAdded     []string `json:"rulesAdded,omitempty"`
	RulesRemoved   []string `json:"rulesRemoved,omitempty"`
	ImportsAdded   []string `json:"importsAdded,omitempty"`
	ImportsRemoved []string `json:"importsRemoved,omitempty"`
	ImportsChanged []string `json:"importsChanged,omitempty"`
}

func summarizeRuleDiff(beforeSource, afterSource string) ruleDiffSummary {
	before, after := ruleMetadata(beforeSource, ""), ruleMetadata(afterSource, "")
	beforeRules := toSet(before.rules)
	afterRules := toSet(after.rules)
	var s ruleDiffSummary
	for r := range afterRules {
		if !beforeRules[r] {
			s.RulesAdded = append(s.RulesAdded, r)
		}
	}
	for r := range beforeRules {
		if !afterRules[r] {
			s.RulesRemoved = append(s.RulesRemoved, r)
		}
	}
	sort.Strings(s.RulesAdded)
	sort.Strings(s.RulesRemoved)

	beforeImps := importMap(before.imports)
	afterImps := importMap(after.imports)
	for name, afterSpec := range afterImps {
		beforeSpec, ok := beforeImps[name]
		if !ok {
			s.ImportsAdded = append(s.ImportsAdded, formatImportSpec(afterSpec))
		} else if formatImportSpec(beforeSpec) != formatImportSpec(afterSpec) {
			s.ImportsChanged = append(s.ImportsChanged, fmt.Sprintf("%s -> %s", formatImportSpec(beforeSpec), formatImportSpec(afterSpec)))
		}
	}
	for name, beforeSpec := range beforeImps {
		if _, ok := afterImps[name]; !ok {
			s.ImportsRemoved = append(s.ImportsRemoved, formatImportSpec(beforeSpec))
		}
	}
	sort.Strings(s.ImportsAdded)
	sort.Strings(s.ImportsRemoved)
	sort.Strings(s.ImportsChanged)
	return s
}

func toSet(items []string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, s := range items {
		m[s] = true
	}
	return m
}

func importMap(items []rulebookImportSpec) map[string]rulebookImportSpec {
	m := make(map[string]rulebookImportSpec, len(items))
	for _, it := range items {
		m[it.Name] = it
	}
	return m
}

func formatImportSpec(spec rulebookImportSpec) string {
	if spec.Version != nil {
		return fmt.Sprintf("%s@%d", spec.Name, *spec.Version)
	}
	return spec.Name + " (latest)"
}

type diffOp struct {
	kind byte // ' ', '-', '+'
	line string
}

type ruleDiffHunkRange struct{ start, end int }

func ruleDiffFindHunkEnd(ops []diffOp, idx, ctxLines int) int {
	end := idx
	for end < len(ops) {
		if ops[end].kind != ' ' {
			end++
			continue
		}
		// Count consecutive context lines.
		eqEnd := end
		for eqEnd < len(ops) && ops[eqEnd].kind == ' ' {
			eqEnd++
		}
		if eqEnd < len(ops) && eqEnd-end <= 2*ctxLines {
			end = eqEnd
			continue
		}
		break
	}
	return end
}

func ruleDiffGroupHunks(ops []diffOp, ctxLines int) []ruleDiffHunkRange {
	var hunks []ruleDiffHunkRange
	for i := 0; i < len(ops); {
		if ops[i].kind == ' ' {
			i++
			continue
		}
		start := i - ctxLines
		if start < 0 {
			start = 0
		}
		end := ruleDiffFindHunkEnd(ops, i, ctxLines)
		hunkEnd := end + ctxLines
		if hunkEnd > len(ops) {
			hunkEnd = len(ops)
		}
		hunks = append(hunks, ruleDiffHunkRange{start: start, end: hunkEnd})
		i = hunkEnd
	}
	return hunks
}

func ruleDiffCountSideLines(ops []diffOp) (aCount, bCount int) {
	for _, op := range ops {
		if op.kind != '+' {
			aCount++
		}
		if op.kind != '-' {
			bCount++
		}
	}
	return aCount, bCount
}

func ruleDiffWriteHunk(out *strings.Builder, ops []diffOp, h ruleDiffHunkRange) {
	aBefore, bBefore := ruleDiffCountSideLines(ops[:h.start])
	aCount, bCount := ruleDiffCountSideLines(ops[h.start:h.end])
	fmt.Fprintf(out, "@@ -%d,%d +%d,%d @@\n", 1+aBefore, aCount, 1+bBefore, bCount)
	for k := h.start; k < h.end; k++ {
		out.WriteByte(ops[k].kind)
		out.WriteString(ops[k].line)
		out.WriteByte('\n')
	}
}

// unifiedDiff produces a git-style unified diff between aText and bText.
func unifiedDiff(aLabel, bLabel, aText, bText string) string {
	if aText == bText {
		return ""
	}
	aLines := splitLines(aText)
	bLines := splitLines(bText)
	ops := diffLines(aLines, bLines)

	const ctxLines = 3
	// Group non-equal ops into hunks separated by > 2*ctxLines equal lines.
	hunks := ruleDiffGroupHunks(ops, ctxLines)
	if len(hunks) == 0 {
		return ""
	}

	var out strings.Builder
	fmt.Fprintf(&out, "--- %s\n+++ %s\n", aLabel, bLabel)
	for _, h := range hunks {
		ruleDiffWriteHunk(&out, ops, h)
	}
	return out.String()
}

func splitLines(text string) []string {
	if text == "" {
		return nil
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(text, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func ruleDiffCommonBounds(a, b []string) (prefix, suffix int) {
	n, m := len(a), len(b)
	for prefix < n && prefix < m && a[prefix] == b[prefix] {
		prefix++
	}
	for suffix < n-prefix && suffix < m-prefix && a[n-1-suffix] == b[m-1-suffix] {
		suffix++
	}
	return prefix, suffix
}

func ruleDiffBuildLCS(midA, midB []string) [][]int {
	na, nb := len(midA), len(midB)
	dp := make([][]int, na+1)
	for i := range dp {
		dp[i] = make([]int, nb+1)
	}
	for i := na - 1; i >= 0; i-- {
		for j := nb - 1; j >= 0; j-- {
			if midA[i] == midB[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}
	return dp
}

func ruleDiffBacktrackLCS(midA, midB []string, dp [][]int, ops []diffOp) []diffOp {
	na, nb := len(midA), len(midB)
	i, j := 0, 0
	for i < na && j < nb {
		if midA[i] == midB[j] {
			ops = append(ops, diffOp{kind: ' ', line: midA[i]})
			i++
			j++
		} else if dp[i+1][j] >= dp[i][j+1] {
			ops = append(ops, diffOp{kind: '-', line: midA[i]})
			i++
		} else {
			ops = append(ops, diffOp{kind: '+', line: midB[j]})
			j++
		}
	}
	for ; i < na; i++ {
		ops = append(ops, diffOp{kind: '-', line: midA[i]})
	}
	for ; j < nb; j++ {
		ops = append(ops, diffOp{kind: '+', line: midB[j]})
	}
	return ops
}

// diffLines computes an LCS-based line diff. Rulebooks are small (< 1000 lines),
// so O(N*M) DP is fast and deterministic.
func diffLines(a, b []string) []diffOp {
	n, m := len(a), len(b)
	// Trim common prefix and suffix for speed.
	prefix, suffix := ruleDiffCommonBounds(a, b)
	midA := a[prefix : n-suffix]
	midB := b[prefix : m-suffix]
	dp := ruleDiffBuildLCS(midA, midB)

	ops := make([]diffOp, 0, n+m)
	for k := 0; k < prefix; k++ {
		ops = append(ops, diffOp{kind: ' ', line: a[k]})
	}
	ops = ruleDiffBacktrackLCS(midA, midB, dp, ops)
	for k := n - suffix; k < n; k++ {
		ops = append(ops, diffOp{kind: ' ', line: a[k]})
	}
	return ops
}
