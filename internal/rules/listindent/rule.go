package listindent

import (
	"bytes"
	"fmt"
	"strconv"

	"github.com/jeduden/mdsmith/internal/lint"
	"github.com/jeduden/mdsmith/internal/rule"
	"github.com/jeduden/mdsmith/internal/rules/astutil"
	"github.com/jeduden/mdsmith/internal/rules/listscan"
	"github.com/jeduden/mdsmith/pkg/goldmark/ast"
)

func init() {
	rule.Register(&Rule{Spaces: 2})
}

// Rule checks that nested list items are indented by the configured number of
// spaces per nesting level.
type Rule struct {
	Spaces int
}

// ID implements rule.Rule.
func (r *Rule) ID() string { return "MDS016" }

// Name implements rule.Rule.
func (r *Rule) Name() string { return "list-indent" }

// Category implements rule.Rule.
func (r *Rule) Category() string { return "list" }

// Check implements rule.Rule. The per-list-item logic reads only the
// item's marker line and its nesting level — never the inline tree — so
// on a parsed File it folds into the engine's shared AST walk
// (rule.WalkNodes), and on a parse-skipped File (f.AST nil) it re-derives
// the same item line and level from f.Lines via listscan (checkLayer0).
// Both resolve the same per-item verdict, so the diagnostics are
// identical.
func (r *Rule) Check(f *lint.File) []lint.Diagnostic {
	if f != nil && f.AST == nil {
		return r.checkLayer0(f)
	}
	return rule.WalkNodes(r, f)
}

// checkLayer0 is the nil-AST counterpart of CheckNode. listscan parses
// the same list items goldmark would, with the same marker line and
// nesting level, so the per-item indent verdict is byte-identical.
func (r *Rule) checkLayer0(f *lint.File) []lint.Diagnostic {
	spaces := r.effectiveSpaces()
	_, items := listscan.Parse(f.Lines)
	var diags []lint.Diagnostic
	stack := make([]int, 0, 8)
	for _, it := range items {
		if it.Level < len(stack) {
			stack = stack[:it.Level]
		}
		if it.Level > 0 {
			expected := 0
			for _, w := range stack {
				expected += max(spaces, w)
			}
			if d, ok := r.verdict(f, it.Level, it.Line, expected); ok {
				diags = append(diags, d)
			}
		}
		w := 2
		if it.Line >= 1 && it.Line <= len(f.Lines) {
			w = markerWidth(f.Lines[it.Line-1])
		}
		stack = append(stack, w)
	}
	return diags
}

// LinesCapable implements rule.LinesChecker: the rule's Check serves the
// nil-AST (parse-skip) path itself by re-deriving list structure from
// f.Lines via listscan, so the engine routes it to Check on a skipped File
// instead of dropping it. Always true.
func (r *Rule) LinesCapable() bool { return true }

// CheckNode implements rule.NodeChecker.
func (r *Rule) CheckNode(n ast.Node, entering bool, f *lint.File) []lint.Diagnostic {
	if !entering {
		return nil
	}
	listItem, ok := n.(*ast.ListItem)
	if !ok {
		return nil
	}
	level := nestingLevel(listItem)
	if level == 0 {
		return nil
	}
	line := firstLineOfListItem(f, listItem)
	expected := expectedIndentForItem(f, listItem, r.effectiveSpaces())
	if d, ok := r.verdict(f, level, line, expected); ok {
		return []lint.Diagnostic{d}
	}
	return nil
}

func (r *Rule) effectiveSpaces() int {
	if r.Spaces <= 0 {
		return 2
	}
	return r.Spaces
}

// expectedIndentForItem computes the expected leading-space indent for a nested
// list item by summing max(spaces, markerWidth) over each ancestor ListItem so
// children under ordered parents (e.g. "1. " -> 3, "10. " -> 4) stay nested per
// CommonMark.
func expectedIndentForItem(f *lint.File, li *ast.ListItem, spaces int) int {
	expected := 0
	for p := li.Parent(); p != nil; p = p.Parent() {
		parentItem, ok := p.(*ast.ListItem)
		if !ok {
			continue
		}
		w := 2
		if pLine := firstLineOfListItem(f, parentItem); pLine >= 1 && pLine <= len(f.Lines) {
			w = markerWidth(f.Lines[pLine-1])
		}
		expected += max(spaces, w)
	}
	return expected
}

// markerWidth returns the CommonMark minimum content offset (marker plus one
// space) for a list item marker line: 2 for unordered markers ("- ", "* ", "+ ")
// and len(digits)+2 for ordered markers ("1. " -> 3, "10. " -> 4).
func markerWidth(line []byte) int {
	i := astutil.CountLeadingSpaces(line)
	if i >= len(line) {
		return 2
	}
	switch line[i] {
	case '-', '*', '+':
		return 2
	}
	if line[i] >= '0' && line[i] <= '9' {
		start := i
		for i < len(line) && line[i] >= '0' && line[i] <= '9' {
			i++
		}
		if i < len(line) && (line[i] == '.' || line[i] == ')') {
			return (i - start) + 2
		}
	}
	return 2
}

// verdict is the shared per-item check both the AST (CheckNode) and Layer
// 0 (checkLayer0) paths drive: level is the item's nesting level and line
// its 1-based marker line. A top-level item (level 0) or an
// out-of-range line is skipped.
func (r *Rule) verdict(f *lint.File, level, line, expectedIndent int) (lint.Diagnostic, bool) {
	if level == 0 {
		return lint.Diagnostic{}, false
	}
	if line < 1 || line > len(f.Lines) {
		return lint.Diagnostic{}, false
	}
	actualIndent := astutil.CountLeadingSpaces(f.Lines[line-1])
	if actualIndent == expectedIndent {
		return lint.Diagnostic{}, false
	}
	return lint.Diagnostic{
		File:     f.Path,
		Line:     line,
		Column:   1,
		RuleID:   r.ID(),
		RuleName: r.Name(),
		Severity: lint.Warning,
		Message: "list indent should be " + strconv.Itoa(expectedIndent) +
			" spaces, found " + strconv.Itoa(actualIndent),
	}, true
}

// nestingLevel returns the nesting depth of a ListItem. A top-level list item
// returns 0. A list item inside a nested list returns 1, etc.
func nestingLevel(li *ast.ListItem) int {
	level := 0
	for p := li.Parent(); p != nil; p = p.Parent() {
		if _, ok := p.(*ast.ListItem); ok {
			level++
		}
	}
	return level
}

func firstLineOfListItem(f *lint.File, li *ast.ListItem) int {
	if li.Lines().Len() > 0 {
		seg := li.Lines().At(0)
		return f.LineOfOffset(seg.Start)
	}
	// Try children.
	if li.HasChildren() {
		for c := li.FirstChild(); c != nil; c = c.NextSibling() {
			line := firstLineOfChild(f, c)
			if line > 0 {
				return line
			}
		}
	}
	return 0
}

// isInlineNode returns true for inline AST nodes whose Lines() method panics.
func isInlineNode(n ast.Node) bool {
	switch n.(type) {
	case *ast.Text, *ast.String, *ast.CodeSpan, *ast.Emphasis,
		*ast.Link, *ast.Image, *ast.AutoLink, *ast.RawHTML:
		return true
	}
	return false
}

func firstLineOfChild(f *lint.File, n ast.Node) int {
	if t, ok := n.(*ast.Text); ok {
		return f.LineOfOffset(t.Segment.Start)
	}
	if isInlineNode(n) {
		if n.HasChildren() {
			for c := n.FirstChild(); c != nil; c = c.NextSibling() {
				line := firstLineOfChild(f, c)
				if line > 0 {
					return line
				}
			}
		}
		return 0
	}
	if n.Lines().Len() > 0 {
		seg := n.Lines().At(0)
		return f.LineOfOffset(seg.Start)
	}
	if n.HasChildren() {
		for c := n.FirstChild(); c != nil; c = c.NextSibling() {
			line := firstLineOfChild(f, c)
			if line > 0 {
				return line
			}
		}
	}
	return 0
}

// Fix implements rule.FixableRule.
func (r *Rule) Fix(f *lint.File) []byte {
	spaces := r.Spaces
	if spaces <= 0 {
		spaces = 2
	}

	adjMap := collectIndentAdjustments(f, spaces)

	if len(adjMap) == 0 {
		result := make([]byte, len(f.Source))
		copy(result, f.Source)
		return result
	}

	var out bytes.Buffer
	out.Grow(len(f.Source))
	for i, line := range f.Lines {
		if i > 0 {
			out.WriteByte('\n')
		}
		lineNum := i + 1
		if expected, ok := adjMap[lineNum]; ok {
			trimmed := bytes.TrimLeft(line, " ")
			for j := 0; j < expected; j++ {
				out.WriteByte(' ')
			}
			out.Write(trimmed)
		} else {
			out.Write(line)
		}
	}
	return out.Bytes()
}

// collectIndentAdjustments walks the AST and returns a map from 1-based line
// number to the expected indent for lines that need adjustment.
func collectIndentAdjustments(f *lint.File, spaces int) map[int]int {
	adjMap := make(map[int]int)

	_ = ast.Walk(f.AST, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}

		listItem, ok := n.(*ast.ListItem)
		if !ok {
			return ast.WalkContinue, nil
		}

		level := nestingLevel(listItem)
		if level == 0 {
			return ast.WalkContinue, nil
		}

		expectedIndent := expectedIndentForItem(f, listItem, spaces)
		line := firstLineOfListItem(f, listItem)
		if line < 1 || line > len(f.Lines) {
			return ast.WalkContinue, nil
		}

		if astutil.CountLeadingSpaces(f.Lines[line-1]) != expectedIndent {
			adjMap[line] = expectedIndent
		}

		return ast.WalkContinue, nil
	})

	return adjMap
}

// ApplySettings implements rule.Configurable.
func (r *Rule) ApplySettings(settings map[string]any) error {
	for k, v := range settings {
		switch k {
		case "spaces":
			n, ok := toIntSetting(v)
			if !ok {
				return fmt.Errorf("list-indent: spaces must be an integer, got %T", v)
			}
			r.Spaces = n
		default:
			return fmt.Errorf("list-indent: unknown setting %q", k)
		}
	}
	return nil
}

// DefaultSettings implements rule.Configurable.
func (r *Rule) DefaultSettings() map[string]any {
	return map[string]any{
		"spaces": 2,
	}
}

// toIntSetting converts a value to int.
func toIntSetting(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case float64:
		return int(n), true
	case int64:
		return int(n), true
	}
	return 0, false
}

var _ rule.Configurable = (*Rule)(nil)
var _ rule.NodeChecker = (*Rule)(nil)

// FixTitle implements rule.QuickFixTitler.
func (r *Rule) FixTitle() string { return "Fix list indentation" }

// enteringKinds is the static node-kind interest CheckNode declares
// via rule.KindScopedChecker; package-level so EnteringKinds returns
// it without allocating.
var enteringKinds = []ast.NodeKind{ast.KindListItem}

// EnteringKinds implements rule.KindScopedChecker: CheckNode only
// reacts to these node kinds, entering visits only.
func (r *Rule) EnteringKinds() []ast.NodeKind { return enteringKinds }

var _ rule.KindScopedChecker = (*Rule)(nil)
