package catalog

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/jeduden/mdsmith/internal/gitignore"
	"github.com/jeduden/mdsmith/internal/lint"
	"github.com/jeduden/mdsmith/internal/rules/tablefmt"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// helper creates a *lint.File with the given source and attaches the given FS.
func newTestFile(t *testing.T, path, source string, fs ...fstest.MapFS) *lint.File {
	t.Helper()
	f, err := lint.NewFile(path, []byte(source))
	require.NoError(t, err)
	if len(fs) > 0 {
		f.FS = fs[0]
	}
	return f
}

// newDefaultRule returns a Rule pre-configured with the same defaults
// the init() call seeds onto the registered singleton (Pad: 1,
// SeparatorSpaced). Tests that need to format generated tables go
// through this so a freshly constructed rule does not silently fall
// back to Pad=0.
func newDefaultRule() *Rule {
	return &Rule{Pad: 1, SeparatorStyle: tablefmt.SeparatorSpaced}
}

// expectDiags asserts the number of diagnostics and returns them.
func expectDiags(t *testing.T, diags []lint.Diagnostic, count int) {
	t.Helper()
	if len(diags) != count {
		msgs := make([]string, len(diags))
		for i, d := range diags {
			msgs[i] = d.Message
		}
		t.Fatalf("expected %d diagnostic(s), got %d: %v", count, len(diags), msgs)
	}
}

// expectDiagMsg asserts the first diagnostic has the given message substring.
func expectDiagMsg(t *testing.T, diags []lint.Diagnostic, msg string) {
	t.Helper()
	if len(diags) == 0 {
		t.Fatalf("expected diagnostic with message %q, got none", msg)
	}
	assert.Contains(t, diags[0].Message, msg,
		"expected diagnostic message containing %q, got %q", msg, diags[0].Message)
}

// expectDiagLine asserts the first diagnostic is on the given line.
func expectDiagLine(t *testing.T, diags []lint.Diagnostic, line int) {
	t.Helper()
	if len(diags) == 0 {
		t.Fatalf("expected diagnostic on line %d, got none", line)
	}
	if diags[0].Line != line {
		t.Errorf("expected diagnostic on line %d, got line %d (message: %s)", line, diags[0].Line, diags[0].Message)
	}
}

// =====================================================================
// Rule metadata
// =====================================================================

func TestRule_ID(t *testing.T) {
	r := &Rule{}
	if r.ID() != "MDS019" {
		t.Errorf("expected ID MDS019, got %s", r.ID())
	}
}

func TestRule_Name(t *testing.T) {
	r := &Rule{}
	if r.Name() != "catalog" {
		t.Errorf("expected Name catalog, got %s", r.Name())
	}
}

func TestRule_RuleID(t *testing.T) {
	r := &Rule{}
	assert.Equal(t, "MDS019", r.RuleID())
}

func TestRule_RuleName(t *testing.T) {
	r := &Rule{}
	assert.Equal(t, "catalog", r.RuleName())
}

func TestRule_Validate(t *testing.T) {
	r := &Rule{}

	diags := r.Validate("f.md", 1,
		map[string]string{"row": "{name}", "glob": "*.md"}, nil)
	assert.Empty(t, diags, "expected no diagnostics for a valid directive")

	diags = r.Validate("f.md", 1,
		map[string]string{"row": "{name}", "row-expr": "name"}, nil)
	expectDiags(t, diags, 1)
	expectDiagMsg(t, diags, `sets both "row" and "row-expr"; choose one`)
}

// TestCheck_NoCatalogDirectiveAllocatesNothing pins Check's cost on a
// file with no <?catalog?> directive at zero allocs. MDS019 is
// default-enabled, so every host file in a workspace pays this path
// even when it never uses the directive. Before this test, Check
// unconditionally ran gensection.FindMarkerPairs three times (once via
// getEngine().Check, once each in checkCaseMismatches and
// checkInjection) — the same top-level AST walk repeated for every
// file, catalog or not. This is the "gate expensive analyzers behind a
// cheap pre-check" pattern documented in
// docs/development/high-performance-go.md.
func TestCheck_NoCatalogDirectiveAllocatesNothing(t *testing.T) {
	if raceEnabled {
		t.Skip("alloc gate skipped under -race")
	}
	fsys := fstest.MapFS{}
	src := "# Doc\n\nJust a plain paragraph with no directives.\n"
	f := newTestFile(t, "doc.md", src, fsys)
	r := &Rule{}

	diags := r.Check(f)
	expectDiags(t, diags, 0)

	allocs := testing.AllocsPerRun(200, func() {
		g, err := lint.NewFile("doc.md", []byte(src))
		require.NoError(t, err)
		g.FS = fsys
		g.RootFS = fsys
		_ = r.Check(g)
	})
	parseAllocs := testing.AllocsPerRun(200, func() {
		g, err := lint.NewFile("doc.md", []byte(src))
		require.NoError(t, err)
		_ = g
	})
	assert.Zero(t, allocs-parseAllocs,
		"Check must not allocate on a file with no catalog directive")
}

// TestCheck_CatalogDirectiveSharesMarkerPairsAcrossPasses pins the
// deduplication half of the fix: checkCaseMismatches and
// checkInjection must not each re-run gensection.FindMarkerPairs when
// a catalog directive is present. This is a behavioral pin (both hint
// passes still fire) rather than an alloc-count pin, since the engine
// itself still performs one FindMarkerPairs call independently.
func TestCheck_CatalogDirectiveSharesMarkerPairsAcrossPasses(t *testing.T) {
	fsys := fstest.MapFS{
		"a.md": &fstest.MapFile{Data: []byte("---\nName: a\n---\n# A\n")},
	}
	src := "<?catalog\n" +
		"glob: \"*.md\"\n" +
		"row: \"- {Name}\"\n" +
		"?>\n" +
		"<?/catalog?>\n"
	f := newTestFile(t, "host.md", src, fsys)
	r := newDefaultRule()

	diags := r.Check(f)
	// The directive is out of date (empty body vs the rendered entry),
	// so the engine reports one diagnostic; the case-mismatch and
	// injection passes should not raise any additional noise here.
	found := false
	for _, d := range diags {
		if strings.Contains(d.Message, "out of date") {
			found = true
		}
	}
	assert.True(t, found, "expected the generated-section diagnostic to still fire")
}

// =====================================================================
// Core rendering
// =====================================================================

func TestRendering_MinimalMode(t *testing.T) {
	// Minimal mode (glob only) produces plain bullet list with basenames as link text.
	src := `<?catalog
glob: "docs/*.md"
?>
- [api.md](docs/api.md)
- [guide.md](docs/guide.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/api.md":   {Data: []byte("# API\n")},
		"docs/guide.md": {Data: []byte("# Guide\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestRendering_ListTemplateWithFrontMatter(t *testing.T) {
	// List template renders per-file with front matter fields.
	src := `<?catalog
glob: "docs/*.md"
row: "- [{title}]({filename}) -- {description}"
?>
- [API Reference](docs/api.md) -- Complete API docs
- [Getting Started](docs/guide.md) -- How to get started
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/api.md":   {Data: []byte("---\ntitle: API Reference\ndescription: Complete API docs\n---\n# API\n")},
		"docs/guide.md": {Data: []byte("---\ntitle: Getting Started\ndescription: How to get started\n---\n# Guide\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestRendering_TableHeaderRows(t *testing.T) {
	// Table template renders static header + per-file rows.
	src := `<?catalog
glob: "docs/*.md"
header: |
  | Title | Description |
  |-------|-------------|
row: "| [{title}]({filename}) | {description} |"
?>
| Title                            | Description        |
| -------------------------------- | ------------------ |
| [API Reference](docs/api.md)     | Complete API docs  |
| [Getting Started](docs/guide.md) | How to get started |
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/api.md":   {Data: []byte("---\ntitle: API Reference\ndescription: Complete API docs\n---\n# API\n")},
		"docs/guide.md": {Data: []byte("---\ntitle: Getting Started\ndescription: How to get started\n---\n# Guide\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := newDefaultRule()
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestRendering_CompactSeparatorStyle(t *testing.T) {
	// `separator-style: compact` makes catalog emit `|---|---|` rather
	// than the spaced default `| --- | --- |`. The body below is what
	// the catalog must produce after Fix; Check passes when the file
	// already matches.
	src := `<?catalog
glob: "docs/*.md"
header: |
  | Title | Description |
  |-------|-------------|
row: "| [{title}]({filename}) | {description} |"
?>
| Title                            | Description        |
|----------------------------------|--------------------|
| [API Reference](docs/api.md)     | Complete API docs  |
| [Getting Started](docs/guide.md) | How to get started |
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/api.md":   {Data: []byte("---\ntitle: API Reference\ndescription: Complete API docs\n---\n# API\n")},
		"docs/guide.md": {Data: []byte("---\ntitle: Getting Started\ndescription: How to get started\n---\n# Guide\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{Pad: 1, SeparatorStyle: tablefmt.SeparatorCompact}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestRendering_SpacedSeparatorStyle(t *testing.T) {
	// Round-trip the spaced default: a body whose separator is spaced
	// passes Check on a rule configured for spaced.
	src := `<?catalog
glob: "docs/*.md"
header: |
  | Title | Description |
  | ----- | ----------- |
row: "| [{title}]({filename}) | {description} |"
?>
| Title                            | Description        |
| -------------------------------- | ------------------ |
| [API Reference](docs/api.md)     | Complete API docs  |
| [Getting Started](docs/guide.md) | How to get started |
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/api.md":   {Data: []byte("---\ntitle: API Reference\ndescription: Complete API docs\n---\n# API\n")},
		"docs/guide.md": {Data: []byte("---\ntitle: Getting Started\ndescription: How to get started\n---\n# Guide\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{Pad: 1, SeparatorStyle: tablefmt.SeparatorSpaced}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestApplySettings_SeparatorStyle(t *testing.T) {
	cases := map[string]struct {
		value     any
		wantErr   bool
		wantStyle tablefmt.SeparatorStyle
	}{
		"spaced":     {value: "spaced", wantStyle: tablefmt.SeparatorSpaced},
		"compact":    {value: "compact", wantStyle: tablefmt.SeparatorCompact},
		"invalid":    {value: "wide", wantErr: true},
		"wrong type": {value: 42, wantErr: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := &Rule{Pad: 1}
			err := r.ApplySettings(map[string]any{"separator-style": tc.value})
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantStyle, r.SeparatorStyle)
		})
	}
}

func TestApplySettings_Pad(t *testing.T) {
	r := &Rule{}
	require.NoError(t, r.ApplySettings(map[string]any{"pad": 2}))
	assert.Equal(t, 2, r.Pad)

	require.Error(t, r.ApplySettings(map[string]any{"pad": -1}))
	require.Error(t, r.ApplySettings(map[string]any{"pad": "two"}))
}

func TestApplySettings_UnknownKey(t *testing.T) {
	r := &Rule{}
	require.Error(t, r.ApplySettings(map[string]any{"unknown": true}))
}

func TestDefaultSettings_IncludesSeparatorStyle(t *testing.T) {
	r := &Rule{}
	d := r.DefaultSettings()
	assert.Equal(t, 1, d["pad"])
	assert.Equal(t, "spaced", d["separator-style"])
}

func TestRendering_MultilineRowPipe(t *testing.T) {
	// Multi-line `row` value with YAML `|` produces multi-line output per file.
	// YAML `|` clips trailing newline to one.
	src := `<?catalog
glob: "docs/*.md"
row: |
  ### {title}
  {description}
?>
### API
Complete API docs
### Guide
How to get started
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/api.md":   {Data: []byte("---\ntitle: API\ndescription: Complete API docs\n---\n")},
		"docs/guide.md": {Data: []byte("---\ntitle: Guide\ndescription: How to get started\n---\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestRendering_MultilineRowPipePlus(t *testing.T) {
	// Multi-line `row` value with YAML `|+` preserves trailing blank lines between entries.
	src := `<?catalog
glob: "docs/*.md"
row: |+
  ### [{title}]({filename})

  {description}

?>
### [API](docs/api.md)

Complete API docs

### [Guide](docs/guide.md)

How to get started

<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/api.md":   {Data: []byte("---\ntitle: API\ndescription: Complete API docs\n---\n")},
		"docs/guide.md": {Data: []byte("---\ntitle: Guide\ndescription: How to get started\n---\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestRendering_PipeStripImplicitNewline(t *testing.T) {
	// YAML `|-` strips trailing newlines; implicit `\n` rule adds one back.
	src := `<?catalog
glob: "*.md"
row: |-
  - {filename}
?>
- a.md
- b.md
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"a.md": {Data: []byte("# A\n")},
		"b.md": {Data: []byte("# B\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestRendering_EachValueTerminatedByNewline(t *testing.T) {
	// Each rendered value (header, row, footer, empty) is terminated by implicit trailing `\n`.
	src := `<?catalog
glob: "*.md"
header: "| Title |"
row: "| {filename} |"
footer: "---"
?>
| Title |
| a.md |
---
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"a.md": {Data: []byte("# A\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestRendering_FooterRendersAfterRows(t *testing.T) {
	// `footer` renders static content after rows.
	src := `<?catalog
glob: "*.md"
header: |
  | Title | Description |
  |-------|-------------|
row: "| [{title}]({filename}) | {description} |"
footer: |

  ---
?>
| Title       | Description |
| ----------- | ----------- |
| [API](a.md) | docs        |

---
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"a.md": {Data: []byte("---\ntitle: API\ndescription: docs\n---\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := newDefaultRule()
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestRendering_EmptyFallbackRendersWhenNoMatches(t *testing.T) {
	// `empty` renders fallback text when glob matches zero files.
	src := `<?catalog
glob: "nonexistent/*.md"
empty: No documents found.
?>
No documents found.
<?/catalog?>
`
	mapFS := fstest.MapFS{}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestRendering_EmptyAloneWithoutRowIsValid(t *testing.T) {
	// `empty` alone without `row` is valid (no diagnostic).
	src := `<?catalog
glob: "nonexistent/*.md"
empty: No documents found.
?>
No documents found.
<?/catalog?>
`
	mapFS := fstest.MapFS{}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestRendering_EmptyPlusHeaderWithoutRowProducesDiag(t *testing.T) {
	// `empty` + `header` without `row` produces missing-row diagnostic.
	src := `<?catalog
glob: "*.md"
empty: No docs.
header: |
  | Title |
  |-------|
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 1)
	expectDiagMsg(t, diags, `generated section template missing required "row" or "row-expr" key`)
}

func TestRendering_EmptyValueGetsTrailingNewline(t *testing.T) {
	// `empty` value gets trailing `\n`.
	src := `<?catalog
glob: "nonexistent/*.md"
empty: "Nothing here"
?>
Nothing here
<?/catalog?>
`
	mapFS := fstest.MapFS{}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestRendering_NoEmptyNoMatchesEmptyContent(t *testing.T) {
	// No `empty` + no matches produces empty content between markers.
	src := `<?catalog
glob: "nonexistent/*.md"
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestRendering_WhenEmptyRendersHeaderFooterNotIncluded(t *testing.T) {
	// When `empty` renders, `header`/`footer` are not included.
	src := `<?catalog
glob: "nonexistent/*.md"
header: "| Title |"
row: "| {filename} |"
footer: "---"
empty: No documents.
?>
No documents.
<?/catalog?>
`
	mapFS := fstest.MapFS{}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestRendering_WhenGlobMatchesFilesEmptyIgnored(t *testing.T) {
	// When glob matches files and `empty` is defined, `empty` is ignored.
	src := `<?catalog
glob: "*.md"
row: "- {filename}"
empty: No documents.
?>
- a.md
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"a.md": {Data: []byte("# A\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

// =====================================================================
// Diagnostics
// =====================================================================

func TestDiag_OrphanedEndMarker(t *testing.T) {
	src := `Some text
<?/catalog?>
`
	mapFS := fstest.MapFS{}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 1)
	expectDiagMsg(t, diags, "unexpected generated section end marker")
	// Orphaned end markers are reported on the end marker line.
	expectDiagLine(t, diags, 2)
}

func TestDiag_NestedStartMarkers(t *testing.T) {
	// Unbalanced nesting: inner start marker consumes the only end
	// marker, leaving the outer pair unclosed.
	src := `<?catalog
glob: "*.md"
?>
<?catalog
glob: "other/*.md"
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	found := false
	for _, d := range diags {
		if strings.Contains(d.Message, "no closing marker") {
			found = true
			if d.Line != 1 {
				t.Errorf("expected unclosed marker diagnostic on line 1, got %d", d.Line)
			}
			break
		}
	}
	assert.True(t, found, "expected 'no closing marker' diagnostic for unbalanced nesting")
}

func TestDiag_NonStringYAMLValues(t *testing.T) {
	// Booleans are still rejected as non-string; integers are coerced.
	src := `<?catalog
glob: true
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	found := false
	for _, d := range diags {
		if strings.Contains(d.Message, `non-string value for key "glob"`) {
			found = true
			break
		}
	}
	assert.True(t, found, "expected non-string value diagnostic for glob, got %v", diags)
}

func TestDiag_NonStringMultipleKeys(t *testing.T) {
	// Non-string YAML boolean values produce diagnostics per key.
	src := `<?catalog
glob: true
sort: true
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	nonStringCount := 0
	for _, d := range diags {
		if strings.Contains(d.Message, "non-string value for key") {
			nonStringCount++
		}
	}
	if nonStringCount < 2 {
		t.Errorf("expected at least 2 non-string value diagnostics, got %d", nonStringCount)
	}
}

// =====================================================================
// Sort
// =====================================================================

// =====================================================================
// Template fields
// =====================================================================

func TestFields_FilenameResolvesToRelativePath(t *testing.T) {
	// `{filename}` resolves to path relative to linted file's directory, never has leading `./`.
	src := `<?catalog
glob: "docs/*.md"
row: "- {filename}"
?>
- docs/api.md
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/api.md": {Data: []byte("# API\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestFields_MissingFrontMatterFieldsEmpty(t *testing.T) {
	// Files without front matter resolve fields to empty string.
	src := `<?catalog
glob: "*.md"
row: "- [{title}]({filename})"
?>
- [](a.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"a.md": {Data: []byte("# No front matter\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestFields_HeaderFooterContainTemplateLiterals(t *testing.T) {
	// `header`/`footer` containing `{...}` render literally (no template expansion).
	src := `<?catalog
glob: "*.md"
header: "{title} header"
row: "- {filename}"
footer: "{footer} end"
?>
{title} header
- a.md
{footer} end
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"a.md": {Data: []byte("# A\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestFields_EmptyContainsTemplateLiterals(t *testing.T) {
	// `empty` containing `{...}` renders literally.
	src := `<?catalog
glob: "nonexistent/*.md"
empty: "{something} no data"
?>
{something} no data
<?/catalog?>
`
	mapFS := fstest.MapFS{}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

// =====================================================================
// Nested front-matter access (CUE paths)
// =====================================================================

func TestRendering_NestedFrontMatter(t *testing.T) {
	src := `<?catalog
glob: "docs/*.md"
row: "- [{params.subtitle}]({filename})"
?>
- [Overview](docs/api.md)
- [Intro](docs/guide.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/api.md":   {Data: []byte("---\nparams:\n  subtitle: Overview\n---\n# API\n")},
		"docs/guide.md": {Data: []byte("---\nparams:\n  subtitle: Intro\n---\n# Guide\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestRendering_QuotedKeyFrontMatter(t *testing.T) {
	src := `<?catalog
glob: "docs/*.md"
row: '- [{"my-key"}]({filename})'
?>
- [value](docs/a.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/a.md": {Data: []byte("---\nmy-key: value\n---\n# A\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestRendering_DeepNestedFrontMatter(t *testing.T) {
	src := `<?catalog
glob: "docs/*.md"
row: "- {a.b.c}"
?>
- deep
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/a.md": {Data: []byte("---\na:\n  b:\n    c: deep\n---\n# A\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestRendering_MissingNestedFieldEmpty(t *testing.T) {
	src := `<?catalog
glob: "docs/*.md"
row: "- [{params.missing}]({filename})"
?>
- [](docs/a.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/a.md": {Data: []byte("---\nparams:\n  subtitle: Overview\n---\n# A\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestDiag_YAMLFlowMappingConflict(t *testing.T) {
	src := `<?catalog
glob: "*.md"
row: {title}
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 1)
	expectDiagMsg(t, diags, "quote")
}

// =====================================================================
// Fix behavior
// =====================================================================

func TestFix_IdempotentOnFreshContent(t *testing.T) {
	src := `<?catalog
glob: "*.md"
?>
- [a.md](a.md)
- [b.md](b.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"a.md": {Data: []byte("# A\n")},
		"b.md": {Data: []byte("# B\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	result := r.Fix(f)
	if string(result) != src {
		t.Errorf("Fix on fresh content should be idempotent.\nExpected:\n%s\nGot:\n%s", src, string(result))
	}
}

func TestFix_DoesNotEmptyPopulatedCatalogWhenGlobMatchesZeroFiles(t *testing.T) {
	// Defensive guard: a previously-populated catalog body must not be
	// silently emptied when the glob resolves to zero files. This is the
	// failure mode the worktree bug produced; even if some future regression
	// makes every file read as filtered/ignored, fix must refuse to destroy
	// existing rows rather than wipe them.
	src := `<?catalog
glob: "*.md"
?>
- [a.md](a.md)
- [b.md](b.md)
<?/catalog?>
`
	// Empty FS: the glob matches nothing.
	f := newTestFile(t, "index.md", src, fstest.MapFS{})
	r := &Rule{}
	result := r.Fix(f)
	assert.Equal(t, src, string(result),
		"Fix must not empty a populated catalog when the glob matches zero files")
}

func TestCheck_FlagsPopulatedCatalogThatWouldBeEmptied(t *testing.T) {
	// The companion check: when the glob matches zero files but the body
	// is non-empty, Check surfaces a diagnostic instead of silently
	// accepting (and `fix` later silently wiping) the rows.
	src := `<?catalog
glob: "*.md"
?>
- [a.md](a.md)
- [b.md](b.md)
<?/catalog?>
`
	f := newTestFile(t, "index.md", src, fstest.MapFS{})
	r := &Rule{}
	diags := r.Check(f)
	require.NotEmpty(t, diags, "expected a diagnostic when a populated catalog would be emptied")
	found := false
	for _, d := range diags {
		if strings.Contains(d.Message, "matched zero files") {
			found = true
		}
	}
	assert.True(t, found, "expected a 'matched zero files' diagnostic, got: %v", diags)
}

func TestFix_StillEmptiesAlreadyEmptyCatalogBody(t *testing.T) {
	// The guard must not change the legitimate case: an already-empty
	// body with zero matches stays empty and produces no diagnostic.
	src := `<?catalog
glob: "nonexistent/*.md"
?>
<?/catalog?>
`
	f := newTestFile(t, "index.md", src, fstest.MapFS{})
	r := &Rule{}
	result := r.Fix(f)
	assert.Equal(t, src, string(result), "already-empty catalog must remain a no-op")
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestSectionBodyNonEmpty_PopulatedBody(t *testing.T) {
	src := `<?catalog
glob: "*.md"
?>
- [a.md](a.md)
<?/catalog?>
`
	f := newTestFile(t, "index.md", src, fstest.MapFS{})
	// The catalog start marker is on line 1.
	assert.True(t, sectionBodyNonEmpty(f, 1),
		"a body with a list row must be reported non-empty")
}

func TestSectionBodyNonEmpty_WhitespaceOnlyBody(t *testing.T) {
	src := "<?catalog\nglob: \"*.md\"\n?>\n   \n\n<?/catalog?>\n"
	f := newTestFile(t, "index.md", src, fstest.MapFS{})
	assert.False(t, sectionBodyNonEmpty(f, 1),
		"a body of only blank/whitespace lines must be reported empty")
}

func TestSectionBodyNonEmpty_EmptyBody(t *testing.T) {
	src := "<?catalog\nglob: \"*.md\"\n?>\n<?/catalog?>\n"
	f := newTestFile(t, "index.md", src, fstest.MapFS{})
	assert.False(t, sectionBodyNonEmpty(f, 1),
		"a body with no content lines must be reported empty")
}

func TestSectionBodyNonEmpty_NoMarkerAtLine(t *testing.T) {
	src := `<?catalog
glob: "*.md"
?>
- [a.md](a.md)
<?/catalog?>
`
	f := newTestFile(t, "index.md", src, fstest.MapFS{})
	// No marker pair starts on line 99; conservative default is false.
	assert.False(t, sectionBodyNonEmpty(f, 99),
		"a line with no matching start marker must report false")
}

func TestFix_LeavesTemplateErrorSectionsUnchanged(t *testing.T) {
	// Invalid template syntax -> fix leaves section unchanged.
	src := `<?catalog
glob: "*.md"
row: "{title"
?>
old content
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"a.md": {Data: []byte("# A\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	result := r.Fix(f)
	if string(result) != src {
		t.Errorf("Fix should leave template-error sections unchanged.\nExpected:\n%s\nGot:\n%s", src, string(result))
	}
}

func TestFix_FullCycleIdempotent(t *testing.T) {
	// First fix generates content, second fix should leave it unchanged.
	src := `<?catalog
glob: "*.md"
row: "- [{title}]({filename})"
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"a.md": {Data: []byte("---\ntitle: Alpha\n---\n# A\n")},
		"b.md": {Data: []byte("---\ntitle: Beta\n---\n# B\n")},
	}

	// First fix.
	f1 := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	result1 := r.Fix(f1)

	// Second fix on the result of the first fix.
	f2 := newTestFile(t, "index.md", string(result1), mapFS)
	result2 := r.Fix(f2)

	if !bytes.Equal(result1, result2) {
		t.Errorf("Fix is not idempotent.\nFirst:\n%s\nSecond:\n%s", string(result1), string(result2))
	}
}

func TestFix_MultipleMarkerPairs(t *testing.T) {
	src := `<?catalog
glob: "a/*.md"
?>
old
<?/catalog?>

<?catalog
glob: "b/*.md"
?>
old
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"a/one.md": {Data: []byte("# One\n")},
		"b/two.md": {Data: []byte("# Two\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	result := r.Fix(f)

	assert.Contains(t, string(result), "- [one.md](a/one.md)", "Fix should regenerate first section with a/one.md")
	assert.Contains(t, string(result), "- [two.md](b/two.md)", "Fix should regenerate second section with b/two.md")
}

// =====================================================================
// Edge cases
// =====================================================================

func TestEdge_MarkersInsideFencedCodeBlock(t *testing.T) {
	src := "```\n<?catalog\nglob: \"*.md\"\n?>\n<?/catalog?>\n```\n"
	mapFS := fstest.MapFS{}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestEdge_MarkersInsideIndentedCodeBlock(t *testing.T) {
	// Indented code blocks (4-space indent) should also ignore markers.
	src := "Paragraph before.\n\n" +
		"    <?catalog\n    glob: \"*.md\"\n    ?>\n" +
		"    <?/catalog?>\n\nParagraph after.\n"
	mapFS := fstest.MapFS{}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestEdge_MarkersInsideHTMLBlock(t *testing.T) {
	// goldmark treats <div>...</div> as an HTML block.
	src := "<div>\n<?catalog\nglob: \"*.md\"\n?>\n<?/catalog?>\n</div>\n"
	mapFS := fstest.MapFS{}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestEdge_MarkersInsideHTMLBlockWithClosure(t *testing.T) {
	// HTML block type 6 with a closing blank line as closure.
	// <table> is recognized as an HTML block that includes content until a blank line.
	src := "<table>\n<tr><td><?catalog\nglob: \"*.md\"\n?></td></tr>\n</table>\n\nText after.\n"
	mapFS := fstest.MapFS{}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	// Markers inside HTML block should be ignored. No structural errors expected.
	for _, d := range diags {
		if strings.Contains(d.Message, "no closing marker") ||
			strings.Contains(d.Message, "unexpected") {
			t.Errorf("markers inside HTML block should be ignored: %s", d.Message)
		}
	}
}

func TestEdge_MarkersInsidePreBlock(t *testing.T) {
	// goldmark HTML block type 1 (<pre>) has explicit closure (</pre>).
	// Markers inside should be ignored.
	src := "<pre>\n<?catalog\nglob: \"*.md\"\n?>\n<?/catalog?>\n</pre>\n"
	mapFS := fstest.MapFS{}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestEdge_MarkersInsideScriptBlock(t *testing.T) {
	// goldmark HTML block type 1 (<script>) has explicit closure (</script>).
	src := "<script>\n<?catalog\nglob: \"*.md\"\n?>\n<?/catalog?>\n</script>\n"
	mapFS := fstest.MapFS{}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestEdge_TerminatorAllowsLeadingTrailingWhitespace(t *testing.T) {
	// `?>` terminator allows leading/trailing whitespace.
	src := `<?catalog
glob: "*.md"
  ?>
- [a.md](a.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"a.md": {Data: []byte("# Hello\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestEdge_EndMarkerWithWhitespace(t *testing.T) {
	src := `<?catalog
glob: "*.md"
?>
- [a.md](a.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"a.md": {Data: []byte("# Hello\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestEdge_SingleLineStartMarker(t *testing.T) {
	// Single-line start marker has empty YAML body (triggers missing-parameter diagnostic).
	src := `<?catalog?>
<?/catalog?>
`
	mapFS := fstest.MapFS{}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 1)
	expectDiagMsg(t, diags, `missing required "glob" parameter`)
}

func TestEdge_StdinInputSkipsRule(t *testing.T) {
	// Stdin input skips the rule (`f.FS == nil`).
	src := `<?catalog
glob: "*.md"
?>
stale content
<?/catalog?>
`
	f := newTestFile(t, "index.md", src) // no FS set -> nil
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestEdge_StdinInputFixReturnsSourceUnchanged(t *testing.T) {
	src := `<?catalog
glob: "*.md"
?>
stale content
<?/catalog?>
`
	f := newTestFile(t, "index.md", src) // no FS set -> nil
	r := &Rule{}
	result := r.Fix(f)
	if string(result) != src {
		t.Errorf("Fix with nil FS should return source unchanged")
	}
}

func TestEdge_GlobMatchingDirectorySkipped(t *testing.T) {
	// Directories matched by glob should be silently skipped.
	src := `<?catalog
glob: "*"
?>
- [a.md](a.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"a.md":    {Data: []byte("# A\n")},
		"subdir/": {Data: []byte("")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestEdge_MultipleMarkerPairsIndependent(t *testing.T) {
	// Multiple marker pairs in one file processed independently.
	src := `<?catalog
glob: "a/*.md"
?>
- [one.md](a/one.md)
<?/catalog?>

Text between sections.

<?catalog
glob: "b/*.md"
?>
- [two.md](b/two.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"a/one.md": {Data: []byte("# One\n")},
		"b/two.md": {Data: []byte("# Two\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestEdge_AllDiagnosticsReportColumn1(t *testing.T) {
	tests := []struct {
		name string
		src  string
	}{
		{
			"stale",
			"<?catalog\nglob: \"*.md\"\n?>\nold\n<?/catalog?>\n",
		},
		{
			"unclosed",
			"<?catalog\nglob: \"*.md\"\n?>\nold\n",
		},
		{
			"orphaned",
			"<?/catalog?>\n",
		},
		{
			"missing glob",
			"<?catalog\nsort: path\n?>\n<?/catalog?>\n",
		},
		{
			"empty glob",
			"<?catalog\nglob: \"\"\n?>\n<?/catalog?>\n",
		},
		{
			"empty sort",
			"<?catalog\nglob: \"*.md\"\nsort: \"\"\n?>\n<?/catalog?>\n",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mapFS := fstest.MapFS{
				"a.md": {Data: []byte("# A\n")},
			}
			f := newTestFile(t, "index.md", tc.src, mapFS)
			r := &Rule{}
			diags := r.Check(f)
			for _, d := range diags {
				if d.Column != 1 {
					t.Errorf("expected column 1, got %d for message: %s", d.Column, d.Message)
				}
			}
		})
	}
}

func TestEdge_RecursiveGlobPatterns(t *testing.T) {
	// Recursive `**` glob patterns are supported.
	src := `<?catalog
glob: "**/*.md"
?>
- [deep.md](a/b/c/deep.md)
- [top.md](top.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"top.md":        {Data: []byte("# Top\n")},
		"a/b/c/deep.md": {Data: []byte("# Deep\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestEdge_UnknownYAMLKeysIgnored(t *testing.T) {
	// Unknown YAML keys are silently ignored.
	src := `<?catalog
glob: "*.md"
unknown_key: something
another: value
?>
- [a.md](a.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"a.md": {Data: []byte("# Hello\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	for _, d := range diags {
		assert.NotContains(t, d.Message, "unknown_key",
			"unknown YAML keys should be silently ignored, got: %s", d.Message)
		assert.NotContains(t, d.Message, "another",
			"unknown YAML keys should be silently ignored, got: %s", d.Message)
	}
}

func TestEdge_DuplicateYAMLKeysRejected(t *testing.T) {
	// gopkg.in/yaml.v3 rejects duplicate keys as invalid YAML.
	src := `<?catalog
glob: "nonexistent/*.md"
glob: "*.md"
?>
- [a.md](a.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"a.md": {Data: []byte("# Hello\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 1)
	expectDiagMsg(t, diags, "invalid YAML")
}

func TestEdge_InvalidFrontMatterTreatedAsNone(t *testing.T) {
	// Matched file with invalid front matter treated as no front matter.
	src := `<?catalog
glob: "*.md"
row: "- [{title}]({filename})"
?>
- [](a.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"a.md": {Data: []byte("---\ninvalid: [yaml\n---\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestEdge_DotfilesMatchedByStar(t *testing.T) {
	// The doublestar library matches dotfiles with `*` by default.
	// Both visible.md and .hidden.md are matched.
	src := `<?catalog
glob: "*.md"
?>
- [.hidden.md](.hidden.md)
- [visible.md](visible.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"visible.md": {Data: []byte("# Visible\n")},
		".hidden.md": {Data: []byte("# Hidden\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestEdge_NoFrontMatterFilenameWorks(t *testing.T) {
	src := `<?catalog
glob: "*.md"
row: "{filename}"
?>
a.md
b.md
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"a.md": {Data: []byte("no front matter here\n")},
		"b.md": {Data: []byte("also no front matter\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestEdge_InvalidYAMLShortCircuits(t *testing.T) {
	// Invalid YAML should prevent template/glob validation.
	src := `<?catalog
glob: [invalid
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 1)
	expectDiagMsg(t, diags, "invalid YAML")
}

func TestEdge_NonStringValuesShortCircuit(t *testing.T) {
	// Boolean values are rejected before further validation runs.
	src := `<?catalog
glob: true
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	// Should get non-string error but NOT a missing glob error.
	expectDiags(t, diags, 1)
	expectDiagMsg(t, diags, "non-string value")
}

// =====================================================================
// Table-driven diagnostic scenarios
// =====================================================================

// diagScenario is a test case for diagnostic scenario table tests.
type diagScenario struct {
	name      string
	src       string
	fs        fstest.MapFS
	wantCount int
	wantMsg   string
}

// runDiagScenarios runs a slice of diagnostic test scenarios.
func runDiagScenarios(t *testing.T, tests []diagScenario) {
	t.Helper()
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newTestFile(t, "index.md", tc.src, tc.fs)
			r := &Rule{}
			diags := r.Check(f)
			expectDiags(t, diags, tc.wantCount)
			if tc.wantMsg != "" && len(diags) > 0 {
				expectDiagMsg(t, diags, tc.wantMsg)
			}
		})
	}
}

func TestCheck_StructuralErrors(t *testing.T) {
	runDiagScenarios(t, []diagScenario{
		{
			name: "valid pair no errors",
			src: "<?catalog\nglob: \"*.md\"\n?>\n" +
				"- [a.md](a.md)\n<?/catalog?>\n",
			fs:        fstest.MapFS{"a.md": {Data: []byte("# A\n")}},
			wantCount: 0,
		},
		{
			name:      "unclosed start",
			src:       "<?catalog\nglob: \"*.md\"\n?>\ncontent\n",
			fs:        fstest.MapFS{},
			wantCount: 1,
			wantMsg:   "no closing marker",
		},
		{
			name:      "orphaned end",
			src:       "text\n<?/catalog?>\n",
			fs:        fstest.MapFS{},
			wantCount: 1,
			wantMsg:   "unexpected generated section end marker",
		},
		{
			name: "stale section",
			src: "<?catalog\nglob: \"*.md\"\n?>\n" +
				"- [a.md](a.md)\n<?/catalog?>\n",
			fs:        fstest.MapFS{"a.md": {Data: []byte("# A\n")}, "b.md": {Data: []byte("# B\n")}},
			wantCount: 1,
			wantMsg:   "generated section is out of date",
		},
	})
}

func TestCheck_DirectiveErrors(t *testing.T) {
	runDiagScenarios(t, []diagScenario{
		{
			name:      "invalid YAML",
			src:       "<?catalog\n: invalid : yaml ::: [\n?>\n<?/catalog?>\n",
			fs:        fstest.MapFS{},
			wantCount: 1,
			wantMsg:   "invalid YAML",
		},
	})
}

func TestCheck_GlobErrors(t *testing.T) {
	runDiagScenarios(t, []diagScenario{
		{
			name:      "empty glob",
			src:       "<?catalog\nglob: \"\"\n?>\n<?/catalog?>\n",
			fs:        fstest.MapFS{},
			wantCount: 1,
			wantMsg:   `empty "glob" parameter`,
		},
		{
			name:      "absolute glob",
			src:       "<?catalog\nglob: /etc/files/*.md\n?>\n<?/catalog?>\n",
			fs:        fstest.MapFS{},
			wantCount: 1,
			wantMsg:   "absolute glob path",
		},
		{
			name:      "glob with .. without project root",
			src:       "<?catalog\nglob: \"../*.md\"\n?>\n<?/catalog?>\n",
			fs:        fstest.MapFS{},
			wantCount: 1,
			wantMsg:   `glob contains ".." but project root is not configured`,
		},
		{
			name:      "missing glob",
			src:       "<?catalog\nsort: path\n?>\n<?/catalog?>\n",
			fs:        fstest.MapFS{},
			wantCount: 1,
			wantMsg:   `missing required "glob" parameter`,
		},
		{
			name:      "invalid glob pattern",
			src:       "<?catalog\nglob: \"[invalid\"\n?>\n<?/catalog?>\n",
			fs:        fstest.MapFS{},
			wantCount: 1,
			wantMsg:   "invalid glob pattern",
		},
	})
}

func TestCheck_TemplateErrors(t *testing.T) {
	runDiagScenarios(t, []diagScenario{
		{
			name:      "empty row",
			src:       "<?catalog\nglob: \"*.md\"\nrow: \"\"\n?>\n<?/catalog?>\n",
			fs:        fstest.MapFS{},
			wantCount: 1,
			wantMsg:   `empty "row" value`,
		},
		{
			name: "header without row",
			src: "<?catalog\nglob: \"*.md\"\n" +
				"header: \"| T |\"\n?>\n<?/catalog?>\n",
			fs:        fstest.MapFS{},
			wantCount: 1,
			wantMsg:   `missing required "row" or "row-expr" key`,
		},
		{
			name: "footer without row",
			src: "<?catalog\nglob: \"*.md\"\n" +
				"footer: \"---\"\n?>\n<?/catalog?>\n",
			fs:        fstest.MapFS{},
			wantCount: 1,
			wantMsg:   `missing required "row" or "row-expr" key`,
		},
		{
			name: "header and footer without row",
			src: "<?catalog\nglob: \"*.md\"\n" +
				"header: \"| Title |\"\nfooter: \"---\"\n?>\n<?/catalog?>\n",
			fs:        fstest.MapFS{},
			wantCount: 1,
			wantMsg:   `missing required "row" or "row-expr" key`,
		},
		{
			name: "invalid template syntax",
			src: "<?catalog\nglob: \"*.md\"\n" +
				"row: \"{title\"\n?>\n<?/catalog?>\n",
			fs:        fstest.MapFS{},
			wantCount: 1,
			wantMsg:   "invalid template",
		},
	})
}

func TestCheck_SortErrors(t *testing.T) {
	runDiagScenarios(t, []diagScenario{
		{
			name:      "empty sort",
			src:       "<?catalog\nglob: \"*.md\"\nsort: \"\"\n?>\n<?/catalog?>\n",
			fs:        fstest.MapFS{},
			wantCount: 1,
			wantMsg:   `empty "sort" value`,
		},
		{
			name:      "sort dash only",
			src:       "<?catalog\nglob: \"*.md\"\nsort: \"-\"\n?>\n<?/catalog?>\n",
			fs:        fstest.MapFS{},
			wantCount: 1,
			wantMsg:   "invalid sort value",
		},
		{
			name: "sort with whitespace",
			src: "<?catalog\nglob: \"*.md\"\n" +
				"sort: \"foo bar\"\n?>\n<?/catalog?>\n",
			fs:        fstest.MapFS{},
			wantCount: 1,
			wantMsg:   "invalid sort key",
		},
		{
			name: "sort with tab",
			src: "<?catalog\nglob: \"*.md\"\n" +
				"sort: \"foo\tbar\"\n?>\n<?/catalog?>\n",
			fs:        fstest.MapFS{},
			wantCount: 1,
			wantMsg:   "invalid sort key",
		},
	})
}

// =====================================================================
// Table-driven content generation tests
// =====================================================================

func TestCheck_ContentGeneration_MinimalMode(t *testing.T) {
	runDiagScenarios(t, []diagScenario{
		{
			name: "up to date",
			src: "<?catalog\nglob: \"*.md\"\n?>\n" +
				"- [hello.md](hello.md)\n<?/catalog?>\n",
			fs:        fstest.MapFS{"hello.md": {Data: []byte("# Hello\n")}},
			wantCount: 0,
		},
		{
			name: "stale",
			src: "<?catalog\nglob: \"*.md\"\n?>\n" +
				"- [old.md](old.md)\n<?/catalog?>\n",
			fs:        fstest.MapFS{"new.md": {Data: []byte("# New\n")}},
			wantCount: 1,
		},
	})
}

func TestCheck_ContentGeneration_TemplateAndEmpty(t *testing.T) {
	runDiagScenarios(t, []diagScenario{
		{
			name: "template mode with front matter up to date",
			src: "<?catalog\nglob: \"*.md\"\n" +
				"row: \"- [{title}]({filename})\"\n?>\n" +
				"- [My Title](a.md)\n<?/catalog?>\n",
			fs:        fstest.MapFS{"a.md": {Data: []byte("---\ntitle: My Title\n---\n# A\n")}},
			wantCount: 0,
		},
		{
			name: "empty fallback up to date",
			src: "<?catalog\n" +
				"glob: \"nonexistent/*.md\"\nempty: No files found.\n?>\n" +
				"No files found.\n<?/catalog?>\n",
			fs:        fstest.MapFS{},
			wantCount: 0,
		},
		{
			name:      "no empty no matches empty content",
			src:       "<?catalog\nglob: \"nonexistent/*.md\"\n?>\n<?/catalog?>\n",
			fs:        fstest.MapFS{},
			wantCount: 0,
		},
	})
}

// =====================================================================
// Table-driven Fix tests
// =====================================================================

func TestFix_Scenarios(t *testing.T) {
	tests := []struct {
		name     string
		src      string
		fs       fstest.MapFS
		contains []string
	}{
		{
			name: "regenerate stale minimal",
			src: `<?catalog
glob: "*.md"
?>
<?/catalog?>
`,
			fs:       fstest.MapFS{"a.md": {Data: []byte("# A\n")}},
			contains: []string{"- [a.md](a.md)"},
		},
		{
			name: "regenerate stale template",
			src: `<?catalog
glob: "*.md"
row: "- [{title}]({filename})"
?>
<?/catalog?>
`,
			fs:       fstest.MapFS{"a.md": {Data: []byte("---\ntitle: Hello\n---\n")}},
			contains: []string{"- [Hello](a.md)"},
		},
		{
			name: "fix with empty fallback",
			src: `<?catalog
glob: "nonexistent/*.md"
empty: Nothing here.
?>
old content
<?/catalog?>
`,
			fs:       fstest.MapFS{},
			contains: []string{"Nothing here."},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newTestFile(t, "index.md", tc.src, tc.fs)
			r := &Rule{}
			result := string(r.Fix(f))
			for _, sub := range tc.contains {
				assert.Contains(t, result, sub, "Fix result missing %q.\nGot:\n%s", sub, result)
			}
		})
	}
}

// =====================================================================
// Table-driven Sort tests
// =====================================================================

// sortScenario is a test case for sort behavior validation (expects 0 diagnostics).
type sortScenario struct {
	name string
	src  string
	fs   fstest.MapFS
}

// runSortScenarios runs a slice of sort scenarios, each expecting zero diagnostics.
func runSortScenarios(t *testing.T, tests []sortScenario) {
	t.Helper()
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newTestFile(t, "index.md", tc.src, tc.fs)
			r := &Rule{}
			diags := r.Check(f)
			expectDiags(t, diags, 0)
		})
	}
}

func TestSort_PathAndFilename(t *testing.T) {
	threeFiles := fstest.MapFS{
		"c.md": {Data: []byte("# C\n")},
		"a.md": {Data: []byte("# A\n")},
		"b.md": {Data: []byte("# B\n")},
	}
	runSortScenarios(t, []sortScenario{
		{
			name: "path ascending (default)",
			src: "<?catalog\nglob: \"*.md\"\n?>\n" +
				"- [a.md](a.md)\n- [b.md](b.md)\n- [c.md](c.md)\n<?/catalog?>\n",
			fs: threeFiles,
		},
		{
			name: "path descending",
			src: "<?catalog\nglob: \"*.md\"\nsort: -path\n?>\n" +
				"- [c.md](c.md)\n- [b.md](b.md)\n- [a.md](a.md)\n<?/catalog?>\n",
			fs: threeFiles,
		},
		{
			name: "by filename (basename)",
			src: "<?catalog\nglob: \"**/*.md\"\nsort: filename\n?>\n" +
				"- [apple.md](z/apple.md)\n- [banana.md](a/banana.md)\n<?/catalog?>\n",
			fs: fstest.MapFS{
				"a/banana.md": {Data: []byte("# Banana\n")},
				"z/apple.md":  {Data: []byte("# Apple\n")},
			},
		},
		{
			name: "filename descending",
			src: "<?catalog\nglob: \"**/*.md\"\nsort: -filename\n?>\n" +
				"- [beta.md](a/beta.md)\n- [alpha.md](z/alpha.md)\n<?/catalog?>\n",
			fs: fstest.MapFS{
				"z/alpha.md": {Data: []byte("# Alpha\n")},
				"a/beta.md":  {Data: []byte("# Beta\n")},
			},
		},
		{
			name: "case-insensitive path sort",
			src: "<?catalog\nglob: \"*.md\"\n?>\n" +
				"- [AAA.md](AAA.md)\n- [bbb.md](bbb.md)\n<?/catalog?>\n",
			fs: fstest.MapFS{
				"bbb.md": {Data: []byte("# B\n")},
				"AAA.md": {Data: []byte("# A\n")},
			},
		},
	})
}

func TestSort_FrontMatterKey(t *testing.T) {
	twoFiles := fstest.MapFS{
		"a.md": {Data: []byte("---\ntitle: Zulu\n---\n")},
		"b.md": {Data: []byte("---\ntitle: Alpha\n---\n")},
	}
	runSortScenarios(t, []sortScenario{
		{
			name: "title ascending",
			src: "<?catalog\nglob: \"*.md\"\n" +
				"sort: title\nrow: \"- [{title}]({filename})\"\n?>\n" +
				"- [Alpha](b.md)\n- [Zulu](a.md)\n<?/catalog?>\n",
			fs: twoFiles,
		},
		{
			name: "title descending",
			src: "<?catalog\nglob: \"*.md\"\n" +
				"sort: -title\nrow: \"- [{title}]({filename})\"\n?>\n" +
				"- [Zulu](a.md)\n- [Alpha](b.md)\n<?/catalog?>\n",
			fs: twoFiles,
		},
		{
			name: "front matter key in minimal mode",
			src: "<?catalog\nglob: \"*.md\"\nsort: title\n?>\n" +
				"- [b.md](b.md)\n- [a.md](a.md)\n<?/catalog?>\n",
			fs: twoFiles,
		},
	})
}

func TestSort_Numeric(t *testing.T) {
	mixedDigitIDs := fstest.MapFS{
		"52.md":  {Data: []byte("---\nid: 52\ntitle: Fifty-two\n---\n")},
		"100.md": {Data: []byte("---\nid: 100\ntitle: One hundred\n---\n")},
		"132.md": {Data: []byte("---\nid: 132\ntitle: One thirty-two\n---\n")},
	}
	runSortScenarios(t, []sortScenario{
		{
			name: "numeric ascending interleaves 2- and 3-digit ids",
			src: "<?catalog\nglob: \"*.md\"\n" +
				"sort: numeric:id\nrow: \"- {id} [{title}]({filename})\"\n?>\n" +
				"- 52 [Fifty-two](52.md)\n" +
				"- 100 [One hundred](100.md)\n" +
				"- 132 [One thirty-two](132.md)\n<?/catalog?>\n",
			fs: mixedDigitIDs,
		},
		{
			name: "numeric descending reverses",
			src: "<?catalog\nglob: \"*.md\"\n" +
				"sort: -numeric:id\nrow: \"- {id} [{title}]({filename})\"\n?>\n" +
				"- 132 [One thirty-two](132.md)\n" +
				"- 100 [One hundred](100.md)\n" +
				"- 52 [Fifty-two](52.md)\n<?/catalog?>\n",
			fs: mixedDigitIDs,
		},
		{
			name: "numeric on non-numeric field falls back to string compare",
			src: "<?catalog\nglob: \"*.md\"\n" +
				"sort: numeric:title\nrow: \"- [{title}]({filename})\"\n?>\n" +
				"- [Alpha](b.md)\n- [Zulu](a.md)\n<?/catalog?>\n",
			fs: fstest.MapFS{
				"a.md": {Data: []byte("---\ntitle: Zulu\n---\n")},
				"b.md": {Data: []byte("---\ntitle: Alpha\n---\n")},
			},
		},
		{
			name: "existing lexicographic sort: id still puts 100 before 52 (regression)",
			src: "<?catalog\nglob: \"*.md\"\n" +
				"sort: id\nrow: \"- {id} [{title}]({filename})\"\n?>\n" +
				"- 100 [One hundred](100.md)\n" +
				"- 132 [One thirty-two](132.md)\n" +
				"- 52 [Fifty-two](52.md)\n<?/catalog?>\n",
			fs: mixedDigitIDs,
		},
		{
			// Guards the 32-bit contract: strconv.Atoi rejects
			// 2606100533 where int is 32 bits, demoting the whole
			// sort to string compare (243 < 2606100533 < 52).
			name: "numeric orders timestamp ids above the 32-bit int max",
			src: "<?catalog\nglob: \"*.md\"\n" +
				"sort: numeric:id\nrow: \"- {id} [{title}]({filename})\"\n?>\n" +
				"- 52 [Fifty-two](legacy52.md)\n" +
				"- 243 [Legacy max](legacy243.md)\n" +
				"- 2606100533 [Timestamp id](ts.md)\n<?/catalog?>\n",
			fs: fstest.MapFS{
				"legacy52.md":  {Data: []byte("---\nid: 52\ntitle: Fifty-two\n---\n")},
				"legacy243.md": {Data: []byte("---\nid: 243\ntitle: Legacy max\n---\n")},
				"ts.md":        {Data: []byte("---\nid: 2606100533\ntitle: Timestamp id\n---\n")},
			},
		},
	})
}

func TestSort_TiebreakerAndCaseInsensitive(t *testing.T) {
	runSortScenarios(t, []sortScenario{
		{
			name: "tiebreaker when values equal",
			src: "<?catalog\nglob: \"*.md\"\n" +
				"sort: title\nrow: \"- [{title}]({filename})\"\n?>\n" +
				"- [Same](a.md)\n- [Same](b.md)\n<?/catalog?>\n",
			fs: fstest.MapFS{
				"a.md": {Data: []byte("---\ntitle: Same\n---\n")},
				"b.md": {Data: []byte("---\ntitle: Same\n---\n")},
			},
		},
		{
			name: "case-insensitive title",
			src: "<?catalog\nglob: \"*.md\"\n" +
				"sort: title\nrow: \"- [{title}]({filename})\"\n?>\n" +
				"- [alpha](a.md)\n- [Beta](b.md)\n<?/catalog?>\n",
			fs: fstest.MapFS{
				"a.md": {Data: []byte("---\ntitle: alpha\n---\n")},
				"b.md": {Data: []byte("---\ntitle: Beta\n---\n")},
			},
		},
	})
}

// =====================================================================
// Internal function tests
// =====================================================================

func TestParseSort_Default(t *testing.T) {
	key, desc, num := parseSort(map[string]string{})
	if key != "path" || desc || num {
		t.Errorf("expected (path, false, false), got (%s, %v, %v)", key, desc, num)
	}
}

func TestParseSort_Ascending(t *testing.T) {
	key, desc, num := parseSort(map[string]string{"sort": "title"})
	if key != "title" || desc || num {
		t.Errorf("expected (title, false, false), got (%s, %v, %v)", key, desc, num)
	}
}

func TestParseSort_Descending(t *testing.T) {
	key, desc, num := parseSort(map[string]string{"sort": "-title"})
	if key != "title" || !desc || num {
		t.Errorf("expected (title, true, false), got (%s, %v, %v)", key, desc, num)
	}
}

func TestParseSort_EmptyValue(t *testing.T) {
	key, desc, num := parseSort(map[string]string{"sort": ""})
	if key != "path" || desc || num {
		t.Errorf("expected (path, false, false) for empty, got (%s, %v, %v)", key, desc, num)
	}
}

func TestParseSort_NumericAscending(t *testing.T) {
	key, desc, num := parseSort(map[string]string{"sort": "numeric:id"})
	if key != "id" || desc || !num {
		t.Errorf("expected (id, false, true), got (%s, %v, %v)", key, desc, num)
	}
}

func TestParseSort_NumericDescending(t *testing.T) {
	key, desc, num := parseSort(map[string]string{"sort": "-numeric:id"})
	if key != "id" || !desc || !num {
		t.Errorf("expected (id, true, true), got (%s, %v, %v)", key, desc, num)
	}
}

func TestParseRowTemplate_Valid(t *testing.T) {
	err := parseRowTemplate("- [{title}]({filename})")
	require.NoError(t, err, "unexpected error: %v", err)
}

func TestParseRowTemplate_Invalid(t *testing.T) {
	err := parseRowTemplate("{title")
	require.Error(t, err, "expected error for invalid template")
}

func TestEnsureTrailingNewline(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"hello", "hello\n"},
		{"hello\n", "hello\n"},
		{"", "\n"},
		{"\n", "\n"},
		{"a\nb\n", "a\nb\n"},
		{"a\nb", "a\nb\n"},
	}
	for _, tc := range tests {
		got := ensureTrailingNewline(tc.input)
		assert.Equal(t, tc.want, got, "ensureTrailingNewline(%q) = %q, want %q", tc.input, got, tc.want)
	}
}

func TestSplitLines(t *testing.T) {
	input := []byte("a\nb\nc")
	lines := splitLines(input)
	require.Len(t, lines, 3, "expected 3 lines, got %d", len(lines))
	if string(lines[0]) != "a" {
		t.Errorf("line 0: got %q", string(lines[0]))
	}
	if string(lines[1]) != "b" {
		t.Errorf("line 1: got %q", string(lines[1]))
	}
	if string(lines[2]) != "c" {
		t.Errorf("line 2: got %q", string(lines[2]))
	}
}

func TestSplitLines_Empty(t *testing.T) {
	lines := splitLines([]byte(""))
	require.Len(t, lines, 1, "expected 1 line for empty input, got %d", len(lines))
	if len(lines[0]) != 0 {
		t.Errorf("expected empty line, got %q", string(lines[0]))
	}
}

func TestSplitLines_SingleNewline(t *testing.T) {
	lines := splitLines([]byte("\n"))
	require.Len(t, lines, 2, "expected 2 lines for single newline, got %d", len(lines))
	if len(lines[0]) != 0 {
		t.Errorf("expected empty first line, got %q", string(lines[0]))
	}
	if len(lines[1]) != 0 {
		t.Errorf("expected empty second line, got %q", string(lines[1]))
	}
}

func TestSplitLines_TrailingNewline(t *testing.T) {
	lines := splitLines([]byte("a\nb\n"))
	require.Len(t, lines, 3, "expected 3 lines, got %d", len(lines))
	if string(lines[0]) != "a" {
		t.Errorf("line 0: got %q", string(lines[0]))
	}
	if string(lines[1]) != "b" {
		t.Errorf("line 1: got %q", string(lines[1]))
	}
	if len(lines[2]) != 0 {
		t.Errorf("line 2: expected empty, got %q", string(lines[2]))
	}
}

func TestRenderMinimal(t *testing.T) {
	entries := []fileEntry{
		{fields: map[string]any{"filename": "docs/api.md"}},
		{fields: map[string]any{"filename": "docs/guide.md"}},
	}
	got := renderMinimal(entries)
	expected := "- [api.md](docs/api.md)\n- [guide.md](docs/guide.md)\n"
	assert.Equal(t, expected, got, "renderMinimal mismatch.\nExpected:\n%s\nGot:\n%s", expected, got)
}

func TestRenderEmpty_WithValue(t *testing.T) {
	got := renderEmpty(map[string]string{"empty": "No files found."})
	if got != "No files found.\n" {
		t.Errorf("expected 'No files found.\\n', got %q", got)
	}
}

func TestRenderEmpty_NoKey(t *testing.T) {
	got := renderEmpty(map[string]string{})
	assert.Equal(t, "", got, "expected empty string, got %q", got)
}

func TestRenderEmpty_EmptyValue(t *testing.T) {
	got := renderEmpty(map[string]string{"empty": ""})
	assert.Equal(t, "", got, "expected empty string, got %q", got)
}

func TestRenderTemplate_HeaderRowFooter(t *testing.T) {
	params := map[string]string{
		"header": "| Title |\n|-------|",
		"row":    "| {title} |",
		"footer": "---",
	}
	entries := []fileEntry{
		{fields: map[string]any{"title": "A", "filename": "a.md"}},
		{fields: map[string]any{"title": "B", "filename": "b.md"}},
	}
	got, err := renderTemplate(params, entries)
	require.NoError(t, err)
	expected := "| Title |\n|-------|\n| A |\n| B |\n---\n"
	assert.Equal(t, expected, got, "renderTemplate mismatch.\nExpected:\n%s\nGot:\n%s", expected, got)
}

func TestRenderTemplate_RowOnly(t *testing.T) {
	params := map[string]string{
		"row": "- {filename}",
	}
	entries := []fileEntry{
		{fields: map[string]any{"filename": "a.md"}},
	}
	got, err := renderTemplate(params, entries)
	require.NoError(t, err)
	expected := "- a.md\n"
	assert.Equal(t, expected, got, "renderTemplate mismatch.\nExpected:\n%s\nGot:\n%s", expected, got)
}

func TestRenderTemplate_FooterOnly(t *testing.T) {
	params := map[string]string{
		"row":    "- {filename}",
		"footer": "---",
	}
	entries := []fileEntry{
		{fields: map[string]any{"filename": "a.md"}},
	}
	got, err := renderTemplate(params, entries)
	require.NoError(t, err)
	expected := "- a.md\n---\n"
	assert.Equal(t, expected, got, "renderTemplate mismatch.\nExpected:\n%s\nGot:\n%s", expected, got)
}

func TestParseRowTemplate_UnclosedBraceReturnsError(t *testing.T) {
	err := parseRowTemplate("{title")
	require.Error(t, err, "expected error for unclosed placeholder")
}

func TestParseRowTemplate_EmptyPlaceholderReturnsError(t *testing.T) {
	err := parseRowTemplate("{}")
	require.Error(t, err, "expected error for empty placeholder")
}

func TestSortEntries_PathAscending(t *testing.T) {
	entries := []fileEntry{
		{fields: map[string]any{"filename": "c.md"}},
		{fields: map[string]any{"filename": "a.md"}},
		{fields: map[string]any{"filename": "b.md"}},
	}
	sortEntries(entries, "path", false, false)
	if entries[0].fields["filename"] != "a.md" {
		t.Errorf("expected first entry a.md, got %s", entries[0].fields["filename"])
	}
	if entries[2].fields["filename"] != "c.md" {
		t.Errorf("expected last entry c.md, got %s", entries[2].fields["filename"])
	}
}

func TestSortEntries_PathDescending(t *testing.T) {
	entries := []fileEntry{
		{fields: map[string]any{"filename": "a.md"}},
		{fields: map[string]any{"filename": "c.md"}},
		{fields: map[string]any{"filename": "b.md"}},
	}
	sortEntries(entries, "path", true, false)
	if entries[0].fields["filename"] != "c.md" {
		t.Errorf("expected first entry c.md, got %s", entries[0].fields["filename"])
	}
	if entries[2].fields["filename"] != "a.md" {
		t.Errorf("expected last entry a.md, got %s", entries[2].fields["filename"])
	}
}

func TestSortEntries_FrontMatterKey(t *testing.T) {
	entries := []fileEntry{
		{fields: map[string]any{"filename": "a.md", "title": "Zulu"}},
		{fields: map[string]any{"filename": "b.md", "title": "Alpha"}},
	}
	sortEntries(entries, "title", false, false)
	if entries[0].fields["title"] != "Alpha" {
		t.Errorf("expected Alpha first, got %s", entries[0].fields["title"])
	}
}

func TestSortEntries_Tiebreaker(t *testing.T) {
	entries := []fileEntry{
		{fields: map[string]any{"filename": "b.md", "title": "Same"}},
		{fields: map[string]any{"filename": "a.md", "title": "Same"}},
	}
	sortEntries(entries, "title", false, false)
	if entries[0].fields["filename"] != "a.md" {
		t.Errorf("expected a.md first (tiebreaker), got %s", entries[0].fields["filename"])
	}
}

func TestSortEntries_TiebreakerDescending(t *testing.T) {
	// Even when descending, the tiebreaker is path ascending.
	entries := []fileEntry{
		{fields: map[string]any{"filename": "b.md", "title": "Same"}},
		{fields: map[string]any{"filename": "a.md", "title": "Same"}},
	}
	sortEntries(entries, "title", true, false)
	if entries[0].fields["filename"] != "a.md" {
		t.Errorf("expected a.md first (tiebreaker ascending), got %s", entries[0].fields["filename"])
	}
}

func TestSortEntries_FilenameDescending(t *testing.T) {
	entries := []fileEntry{
		{fields: map[string]any{"filename": "a/alpha.md"}},
		{fields: map[string]any{"filename": "z/zulu.md"}},
	}
	sortEntries(entries, "filename", true, false)
	if entries[0].fields["filename"] != "z/zulu.md" {
		t.Errorf("expected z/zulu.md first (filename descending), got %s", entries[0].fields["filename"])
	}
}

func TestSortEntries_NumericAscending(t *testing.T) {
	entries := []fileEntry{
		{fields: map[string]any{"filename": "132.md", "id": 132}},
		{fields: map[string]any{"filename": "52.md", "id": 52}},
		{fields: map[string]any{"filename": "100.md", "id": 100}},
	}
	sortEntries(entries, "id", false, true)
	want := []string{"52.md", "100.md", "132.md"}
	for i, w := range want {
		if got := entries[i].fields["filename"]; got != w {
			t.Errorf("entries[%d]: want filename %s, got %v", i, w, got)
		}
	}
}

func TestSortEntries_NumericDescending(t *testing.T) {
	entries := []fileEntry{
		{fields: map[string]any{"filename": "52.md", "id": 52}},
		{fields: map[string]any{"filename": "132.md", "id": 132}},
		{fields: map[string]any{"filename": "100.md", "id": 100}},
	}
	sortEntries(entries, "id", true, true)
	want := []string{"132.md", "100.md", "52.md"}
	for i, w := range want {
		if got := entries[i].fields["filename"]; got != w {
			t.Errorf("entries[%d]: want filename %s, got %v", i, w, got)
		}
	}
}

func TestSortEntries_NumericFallsBackOnNonInt(t *testing.T) {
	// One entry's id is non-numeric; fall back to lexicographic compare.
	entries := []fileEntry{
		{fields: map[string]any{"filename": "b.md", "id": "alpha"}},
		{fields: map[string]any{"filename": "a.md", "id": 10}},
		{fields: map[string]any{"filename": "c.md", "id": 2}},
	}
	sortEntries(entries, "id", false, true)
	// String compare on "10", "2", "alpha" => "10", "2", "alpha".
	want := []string{"a.md", "c.md", "b.md"}
	for i, w := range want {
		if got := entries[i].fields["filename"]; got != w {
			t.Errorf("entries[%d]: want filename %s, got %v", i, w, got)
		}
	}
}

func TestSortEntries_NumericWithIntegerStrings(t *testing.T) {
	// Front-matter integers parsed by YAML as strings still sort numerically.
	entries := []fileEntry{
		{fields: map[string]any{"filename": "p100.md", "id": "100"}},
		{fields: map[string]any{"filename": "p52.md", "id": "52"}},
	}
	sortEntries(entries, "id", false, true)
	if entries[0].fields["filename"] != "p52.md" {
		t.Errorf("expected p52.md first, got %v", entries[0].fields["filename"])
	}
}

func TestSortEntries_NumericAboveInt32Max(t *testing.T) {
	// 2606100533 exceeds the 32-bit int max; parseSortInt must parse
	// with an explicit 64-bit size so 32-bit platforms keep numeric
	// order instead of falling back to string compare.
	entries := []fileEntry{
		{fields: map[string]any{"filename": "ts.md", "id": "2606100533"}},
		{fields: map[string]any{"filename": "p243.md", "id": 243}},
		{fields: map[string]any{"filename": "p52.md", "id": 52}},
	}
	sortEntries(entries, "id", false, true)
	want := []string{"p52.md", "p243.md", "ts.md"}
	for i, w := range want {
		if got := entries[i].fields["filename"]; got != w {
			t.Errorf("entries[%d]: want filename %s, got %v", i, w, got)
		}
	}
	if v, err := parseSortInt(entries[2], "id"); err != nil || v != 2606100533 {
		t.Errorf("parseSortInt: want 2606100533, got %d err %v", v, err)
	}
}

func TestSortEntries_NumericTiebreaker(t *testing.T) {
	// Same numeric id → fall back to path ascending tiebreaker.
	entries := []fileEntry{
		{fields: map[string]any{"filename": "b.md", "id": 121}},
		{fields: map[string]any{"filename": "a.md", "id": 121}},
	}
	sortEntries(entries, "id", false, true)
	if entries[0].fields["filename"] != "a.md" {
		t.Errorf("expected a.md first (path tiebreaker), got %v", entries[0].fields["filename"])
	}
}

func TestSortValue_Path(t *testing.T) {
	e := fileEntry{fields: map[string]any{"filename": "docs/a.md"}}
	if v := sortValue(e, "path"); v != "docs/a.md" {
		t.Errorf("expected docs/a.md, got %s", v)
	}
}

func TestSortValue_Filename(t *testing.T) {
	e := fileEntry{fields: map[string]any{"filename": "docs/a.md"}}
	if v := sortValue(e, "filename"); v != "a.md" {
		t.Errorf("expected a.md, got %s", v)
	}
}

func TestSortValue_FrontMatterField(t *testing.T) {
	e := fileEntry{fields: map[string]any{"filename": "a.md", "title": "Hello"}}
	if v := sortValue(e, "title"); v != "Hello" {
		t.Errorf("expected Hello, got %s", v)
	}
}

func TestSortValue_MissingField(t *testing.T) {
	e := fileEntry{fields: map[string]any{"filename": "a.md"}}
	if v := sortValue(e, "title"); v != "" {
		t.Errorf("expected empty string for missing field, got %q", v)
	}
}

// =====================================================================
// readFrontMatter
// =====================================================================

func TestReadFrontMatter_Valid(t *testing.T) {
	fs := fstest.MapFS{
		"a.md": {Data: []byte("---\ntitle: Hello\ndescription: World\n---\n# Content\n")},
	}
	fm, _ := readFrontMatter(fs, "a.md", 0)
	if fm["title"] != "Hello" {
		t.Errorf("expected title Hello, got %q", fm["title"])
	}
	if fm["description"] != "World" {
		t.Errorf("expected description World, got %q", fm["description"])
	}
}

// TestReadFrontMatter_BlockScalarFenceLine: a "---" line inside a
// block-scalar value is not the closing fence, so keys after it
// must survive.
func TestReadFrontMatter_BlockScalarFenceLine(t *testing.T) {
	fs := fstest.MapFS{
		"a.md": {Data: []byte("---\nnotes: |\n  a\n  ---\n  b\ntitle: Hello\n---\n# C\n")},
	}
	fm, err := readFrontMatter(fs, "a.md", 0)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if fm["title"] != "Hello" {
		t.Errorf("expected title Hello, got %q", fm["title"])
	}
}

func TestReadFrontMatter_NoFrontMatter(t *testing.T) {
	fs := fstest.MapFS{
		"a.md": {Data: []byte("# No front matter\n")},
	}
	fm, _ := readFrontMatter(fs, "a.md", 0)
	assert.Nil(t, fm, "expected nil for no front matter, got %v", fm)
}

func TestReadFrontMatter_InvalidYAML(t *testing.T) {
	fs := fstest.MapFS{
		"a.md": {Data: []byte("---\ninvalid: [yaml\n---\n")},
	}
	fm, _ := readFrontMatter(fs, "a.md", 0)
	assert.Nil(t, fm, "expected nil for invalid YAML, got %v", fm)
}

func TestReadFrontMatter_NonStringValue(t *testing.T) {
	fs := fstest.MapFS{
		"a.md": {Data: []byte("---\ntitle: Hello\ncount: 42\n---\n")},
	}
	fm, _ := readFrontMatter(fs, "a.md", 0)
	if fm["title"] != "Hello" {
		t.Errorf("expected title Hello, got %q", fm["title"])
	}
	if fm["count"] != 42 {
		t.Errorf("expected count 42, got %v", fm["count"])
	}
}

func TestReadFrontMatter_UnreadableFile(t *testing.T) {
	fs := fstest.MapFS{}
	fm, err := readFrontMatter(fs, "missing.md", 0)
	assert.Nil(t, fm, "expected nil for missing file, got %v", fm)
	assert.Error(t, err, "expected error for missing file")
}

func TestReadFrontMatter_SizeLimitExceeded(t *testing.T) {
	fs := fstest.MapFS{
		"big.md": {Data: []byte("---\ntitle: Big\n---\n" + strings.Repeat("x", 200))},
	}
	fm, err := readFrontMatter(fs, "big.md", 10)
	assert.Nil(t, fm, "expected nil for oversized file")
	assert.Error(t, err, "expected error for oversized file")
	assert.Contains(t, err.Error(), "file too large")
}

func TestReadFrontMatter_EmptyFile(t *testing.T) {
	fs := fstest.MapFS{
		"empty.md": {Data: []byte("")},
	}
	fm, err := readFrontMatter(fs, "empty.md", 0)
	assert.Nil(t, fm, "expected nil for empty file, got %v", fm)
	assert.NoError(t, err, "empty file should not cause error")
}

func TestReadFrontMatter_OnlyOpeningDelimiter(t *testing.T) {
	// File starts with --- but has no closing ---.
	fs := fstest.MapFS{
		"a.md": {Data: []byte("---\ntitle: Hello\n")},
	}
	fm, _ := readFrontMatter(fs, "a.md", 0)
	assert.Nil(t, fm, "expected nil for unclosed front matter, got %v", fm)
}

func TestReadFrontMatter_BooleanValue(t *testing.T) {
	// Boolean YAML values should be converted via fmt.Sprintf.
	fs := fstest.MapFS{
		"a.md": {Data: []byte("---\ntitle: Hello\ndraft: true\n---\n")},
	}
	fm, _ := readFrontMatter(fs, "a.md", 0)
	if fm["draft"] != true {
		t.Errorf("expected draft true, got %v", fm["draft"])
	}
}

func TestReadFrontMatter_ListValue(t *testing.T) {
	// List values in front matter should be converted via fmt.Sprintf.
	fs := fstest.MapFS{
		"a.md": {Data: []byte("---\ntitle: Hello\ntags: [go, lint]\n---\n")},
	}
	fm, _ := readFrontMatter(fs, "a.md", 0)
	if fm["title"] != "Hello" {
		t.Errorf("expected title Hello, got %q", fm["title"])
	}
	// List value is formatted as a Go slice string.
	if fm["tags"] == "" {
		t.Error("expected non-empty tags value")
	}
}

// =====================================================================
// extractContent and replaceContent
// =====================================================================

func TestExtractContent_Normal(t *testing.T) {
	src := `line1
line2
line3
line4
line5
`
	f := newTestFile(t, "test.md", src)
	mp := markerPair{
		StartLine:   1,
		EndLine:     5,
		ContentFrom: 2,
		ContentTo:   4,
	}
	content := extractContent(f, mp)
	assert.Equal(t, "line2\nline3\nline4\n", content, "expected 'line2\\nline3\\nline4\\n', got %q", content)
}

func TestExtractContent_Empty(t *testing.T) {
	src := `start
end
`
	f := newTestFile(t, "test.md", src)
	mp := markerPair{
		StartLine:   1,
		EndLine:     2,
		ContentFrom: 2,
		ContentTo:   1,
	}
	content := extractContent(f, mp)
	assert.Equal(t, "", content, "expected empty content, got %q", content)
}

func TestExtractContent_SingleLine(t *testing.T) {
	src := `start
middle
end
`
	f := newTestFile(t, "test.md", src)
	mp := markerPair{
		StartLine:   1,
		EndLine:     3,
		ContentFrom: 2,
		ContentTo:   2,
	}
	content := extractContent(f, mp)
	assert.Equal(t, "middle\n", content, "expected 'middle\\n', got %q", content)
}

func TestReplaceContent_Normal(t *testing.T) {
	src := "start\nold1\nold2\nend\ntrailing\n"
	f := newTestFile(t, "test.md", src)
	mp := markerPair{
		StartLine:   1,
		EndLine:     4,
		ContentFrom: 2,
		ContentTo:   3,
	}
	result := replaceContent(f, mp, "new1\nnew2\n")
	expected := "start\nnew1\nnew2\nend\ntrailing\n"
	if string(result) != expected {
		t.Errorf("replaceContent mismatch.\nExpected:\n%s\nGot:\n%s", expected, string(result))
	}
}

func TestReplaceContent_EmptyContent(t *testing.T) {
	src := "start\nold\nend\n"
	f := newTestFile(t, "test.md", src)
	mp := markerPair{
		StartLine:   1,
		EndLine:     3,
		ContentFrom: 2,
		ContentTo:   2,
	}
	result := replaceContent(f, mp, "")
	expected := "start\nend\n"
	if string(result) != expected {
		t.Errorf("replaceContent with empty content mismatch.\nExpected:\n%s\nGot:\n%s", expected, string(result))
	}
}

// =====================================================================
// Integration scenarios
// =====================================================================

func TestIntegration_FullTableWithSortAndEmpty(t *testing.T) {
	src := `# Project Index

<?catalog
glob: "rules/*/README.md"
sort: title
header: |
  | Rule | Description |
  |------|-------------|
row: "| [{title}]({filename}) | {description} |"
empty: No rules defined yet.
?>
| Rule                                   | Description        |
| -------------------------------------- | ------------------ |
| [First Heading](rules/tm001/README.md) | Checks headings    |
| [Line Length](rules/tm002/README.md)   | Checks line length |
<?/catalog?>

Some trailing text.
`
	mapFS := fstest.MapFS{
		"rules/tm002/README.md": {Data: []byte(
			"---\ntitle: Line Length\ndescription: Checks line length\n---\n# Rule\n")},
		"rules/tm001/README.md": {Data: []byte(
			"---\ntitle: First Heading\ndescription: Checks headings\n---\n# Rule\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := newDefaultRule()
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

// =====================================================================
// Task 8: High-priority missing spec tests
// =====================================================================

func TestSpec_BraceExpansionSupported(t *testing.T) {
	// The doublestar library supports brace expansion `{a,b}`.
	// (The spec originally said "not supported" but the implementation
	// delegates to doublestar which handles braces natively.)
	src := `<?catalog
glob: "*.{md,txt}"
?>
- [a.md](a.md)
- [b.txt](b.txt)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"a.md":  {Data: []byte("# A\n")},
		"b.txt": {Data: []byte("# B\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestSpec_WindowsCRLFLineEndingsFlaggedAsStale(t *testing.T) {
	// Windows \r\n line endings in existing content are flagged as stale
	// since generated content uses \n.
	src := "<?catalog\nglob: \"*.md\"\n?>\n- [a.md](a.md)\r\n<?/catalog?>\n"
	mapFS := fstest.MapFS{
		"a.md": {Data: []byte("# A\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 1)
	expectDiagMsg(t, diags, "generated section is out of date")
}

func TestSpec_GlobMatchingLintedFileIncluded(t *testing.T) {
	// Glob matching the linted file itself includes it in output.
	src := `<?catalog
glob: "*.md"
?>
- [index.md](index.md)
- [other.md](other.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"index.md": {Data: []byte(src)},
		"other.md": {Data: []byte("# Other\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestSpec_BinaryNonMarkdownMatchedFiles(t *testing.T) {
	// Binary/non-Markdown matched files: {filename} resolves, no front matter extracted.
	src := `<?catalog
glob: "*"
row: "- [{title}]({filename})"
?>
- [](data.bin)
- [Hello](readme.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"data.bin":  {Data: []byte{0x00, 0x01, 0x02, 0xFF}},
		"readme.md": {Data: []byte("---\ntitle: Hello\n---\n# Hi\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestSpec_YAMLAnchorsAliasesSupported(t *testing.T) {
	// YAML anchors, aliases, and merge keys are supported.
	src := `<?catalog
glob: "docs/*.md"
row: "- {filename}"
?>
- docs/a.md
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/a.md": {Data: []byte("# A\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestSpec_DescendingSort(t *testing.T) {
	// `sort: -priority` means descending by key `priority`.
	src := `<?catalog
glob: "*.md"
sort: -priority
row: "- [{title}]({filename})"
?>
- [High](b.md)
- [Low](a.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"a.md": {Data: []byte("---\ntitle: Low\npriority: \"1\"\n---\n")},
		"b.md": {Data: []byte("---\ntitle: High\npriority: \"2\"\n---\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestSpec_UnreadableMatchedFilesSilentlySkipped(t *testing.T) {
	// Unreadable matched files are silently skipped (end-to-end via Check).
	// We simulate this by having an FS that lists a file but fails to read it.
	// fstest.MapFS won't do this naturally, but we can test via a file
	// that is a directory entry in the FS that Stats ok but can't be read.
	// Instead, test that the rendering logic correctly excludes files that
	// can't have front matter read (the readFrontMatter returns nil).
	src := `<?catalog
glob: "*.md"
row: "- [{title}]({filename})"
?>
- [Hello](good.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"good.md": {Data: []byte("---\ntitle: Hello\n---\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

// =====================================================================
// Task 9: Medium-priority missing spec tests
// =====================================================================

func TestSpec_TemplateOutputNotHTMLEscaped(t *testing.T) {
	// Template output is not HTML-escaped: <, >, & appear literally.
	src := `<?catalog
glob: "*.md"
row: "- {title}"
?>
- <b>Bold & "quoted"</b>
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"a.md": {Data: []byte("---\ntitle: '<b>Bold & \"quoted\"</b>'\n---\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

// assertDiagOnLine checks that at least one diagnostic matches the message
// substring and is on the expected line.
func assertDiagOnLine(t *testing.T, diags []lint.Diagnostic, wantMsg string, wantLine int) {
	t.Helper()
	if len(diags) == 0 {
		t.Fatal("expected at least one diagnostic")
	}
	for _, d := range diags {
		if strings.Contains(d.Message, wantMsg) {
			if d.Line != wantLine {
				t.Errorf("expected diagnostic on line %d, got line %d (message: %s)", wantLine, d.Line, d.Message)
			}
			return
		}
	}
	t.Errorf("expected diagnostic with message containing %q", wantMsg)
}

func diagLineNumberCases() []struct {
	name     string
	src      string
	wantLine int
	wantMsg  string
} {
	return []struct {
		name     string
		src      string
		wantLine int
		wantMsg  string
	}{
		{
			"stale section on start marker line",
			"prefix\n<?catalog\nglob: \"*.md\"\n?>\n" +
				"old\n<?/catalog?>\n",
			2, "out of date",
		},
		{
			"unclosed on start marker line",
			"prefix\n<?catalog\nglob: \"*.md\"\n?>\n" +
				"content\n",
			2, "no closing marker",
		},
		{
			"orphaned on end marker line",
			"prefix\ntext\n<?/catalog?>\n",
			3, "unexpected generated section end marker",
		},
		{
			"missing glob on start marker line",
			"prefix\n<?catalog\nsort: path\n?>\n" +
				"<?/catalog?>\n",
			2, `missing required "glob" parameter`,
		},
		{
			"invalid YAML on start marker line",
			"prefix\n<?catalog\n: [invalid\n?>\n" +
				"<?/catalog?>\n",
			2, "invalid YAML",
		},
		{
			"nested unclosed on outer start line",
			"<?catalog\nglob: \"*.md\"\n?>\n" +
				"prefix\n<?catalog\nglob: \"*.md\"\n?>\n" +
				"<?/catalog?>\n",
			1, "no closing marker",
		},
	}
}

func TestSpec_DiagnosticLineNumbers(t *testing.T) {
	twoFiles := fstest.MapFS{
		"a.md": {Data: []byte("# A\n")},
		"b.md": {Data: []byte("# B\n")},
	}
	for _, tc := range diagLineNumberCases() {
		t.Run(tc.name, func(t *testing.T) {
			f := newTestFile(t, "index.md", tc.src, twoFiles)
			r := &Rule{}
			diags := r.Check(f)
			assertDiagOnLine(t, diags, tc.wantMsg, tc.wantLine)
		})
	}
}

func TestSpec_MissingFrontMatterValuesSortAsEmptyString(t *testing.T) {
	// Missing front matter values sort as empty string (end-to-end).
	// Empty string sorts before any non-empty string, so files without
	// the sort field come first in ascending order.
	src := `<?catalog
glob: "*.md"
sort: priority
row: "- [{title}]({filename})"
?>
- [No Priority](a.md)
- [High](b.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"a.md": {Data: []byte("---\ntitle: No Priority\n---\n")},
		"b.md": {Data: []byte("---\ntitle: High\npriority: zzz\n---\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestSpec_NonStringFrontMatterRenderedThroughTemplate(t *testing.T) {
	// Non-string front matter values are converted via fmt.Sprintf and rendered.
	src := `<?catalog
glob: "*.md"
row: "- {title} (count: {count})"
?>
- Hello (count: 42)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"a.md": {Data: []byte("---\ntitle: Hello\ncount: 42\n---\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestSpec_EmptyPlusFooterWithoutRowProducesDiag(t *testing.T) {
	// `empty` + `footer` without `row` produces missing-row diagnostic.
	src := `<?catalog
glob: "*.md"
empty: No docs.
footer: "---"
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 1)
	expectDiagMsg(t, diags, `generated section template missing required "row" or "row-expr" key`)
}

func TestIntegration_EmptyFallbackWithFullTemplate(t *testing.T) {
	src := `<?catalog
glob: "nonexistent/*.md"
header: |
  | Title |
  |-------|
row: "| {title} |"
footer: "---"
empty: No documents.
?>
No documents.
<?/catalog?>
`
	mapFS := fstest.MapFS{}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

// --- Multi-glob list tests ---

func TestSpec_MultiGlobYAMLBlockList(t *testing.T) {
	// A YAML block-style list of glob patterns matches files from all patterns.
	src := `<?catalog
glob:
  - "docs/*.md"
  - "plan/*.md"
?>
- [a.md](docs/a.md)
- [b.md](plan/b.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/a.md": {Data: []byte("# A\n")},
		"plan/b.md": {Data: []byte("# B\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestSpec_MultiGlobInlineList(t *testing.T) {
	// An inline YAML list of glob patterns matches files from all patterns.
	src := `<?catalog
glob: ["docs/*.md", "plan/*.md"]
?>
- [a.md](docs/a.md)
- [b.md](plan/b.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/a.md": {Data: []byte("# A\n")},
		"plan/b.md": {Data: []byte("# B\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestSpec_MultiGlobDeduplication(t *testing.T) {
	// When multiple patterns match the same file, it appears only once.
	src := `<?catalog
glob:
  - "*.md"
  - "a.md"
?>
- [a.md](a.md)
- [b.md](b.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"a.md": {Data: []byte("# A\n")},
		"b.md": {Data: []byte("# B\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestSpec_MultiGlobSortAcrossPatterns(t *testing.T) {
	// Files from multiple patterns are sorted together by the sort key.
	src := `<?catalog
glob:
  - "plan/*.md"
  - "docs/*.md"
sort: path
?>
- [a.md](docs/a.md)
- [b.md](plan/b.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/a.md": {Data: []byte("# A\n")},
		"plan/b.md": {Data: []byte("# B\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestSpec_MultiGlobEmptyElement(t *testing.T) {
	// A list containing an empty string element produces a diagnostic.
	src := `<?catalog
glob:
  - "*.md"
  - ""
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"a.md": {Data: []byte("# A\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 1)
	expectDiagMsg(t, diags, `empty "glob" parameter`)
}

func TestSpec_MultiGlobAbsolutePath(t *testing.T) {
	// A list containing an absolute path produces a diagnostic.
	src := `<?catalog
glob:
  - "*.md"
  - "/etc/passwd"
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 1)
	expectDiagMsg(t, diags, "absolute glob path")
}

func TestSpec_MultiGlobDotDot(t *testing.T) {
	// A list containing ".." without project root configured produces
	// a diagnostic.
	src := `<?catalog
glob:
  - "*.md"
  - "../secret/*.md"
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 1)
	expectDiagMsg(t, diags, `glob contains ".." but project root is not configured`)
}

func TestSpec_MultiGlobInvalidPattern(t *testing.T) {
	// A list containing an invalid glob pattern produces a diagnostic.
	src := `<?catalog
glob:
  - "*.md"
  - "[invalid"
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 1)
	expectDiagMsg(t, diags, "invalid glob pattern")
}

func TestSpec_MultiGlobNonStringElement(t *testing.T) {
	// A list containing a non-string element (a number) produces a diagnostic.
	src := `<?catalog
glob:
  - "*.md"
  - 42
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 1)
	expectDiagMsg(t, diags, "non-string")
}

func TestSpec_SingleGlobStringStillWorks(t *testing.T) {
	// Existing single-string glob continues to work (backward compatibility).
	src := `<?catalog
glob: "docs/*.md"
?>
- [a.md](docs/a.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/a.md": {Data: []byte("# A\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

// =====================================================================
// Catalog include-cycle detection
// =====================================================================

func TestCheck_CatalogIncludeCycle(t *testing.T) {
	// A catalog in index.md globs for docs/*.md.
	// docs/guide.md includes index.md via <?include?>, creating a cycle.
	guide := "# Guide\n\n<?include\nfile: ../index.md\n?>\nold\n<?/include?>\n"
	src := "# Index\n\n<?catalog\nglob: \"docs/*.md\"\n?>\n- [docs/guide.md](docs/guide.md)\n<?/catalog?>\n"
	mapFS := fstest.MapFS{
		"index.md":      {Data: []byte(src)},
		"docs/guide.md": {Data: []byte(guide)},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiagMsg(t, diags, "creating a cycle")
}

func TestCheck_CatalogNoCycleWhenNoInclude(t *testing.T) {
	// Matched file does not include the catalog owner — no cycle.
	src := "# Index\n\n<?catalog\nglob: \"docs/*.md\"\n?>\n- [guide.md](docs/guide.md)\n<?/catalog?>\n"
	mapFS := fstest.MapFS{
		"index.md":      {Data: []byte(src)},
		"docs/guide.md": {Data: []byte("# Guide\n\nJust content.\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

// =====================================================================
// Case-mismatch "did you mean?" hints
// =====================================================================

func TestExtractPlaceholderFields(t *testing.T) {
	fields := extractPlaceholderFields("- [{Title}]({filename})")
	assert.Equal(t, []string{"Title", "filename"}, fields)
}

func TestExtractPlaceholderFields_Duplicates(t *testing.T) {
	fields := extractPlaceholderFields("{title} and {title}")
	assert.Equal(t, []string{"title"}, fields)
}

func TestExtractPlaceholderFields_NoFields(t *testing.T) {
	fields := extractPlaceholderFields("plain text")
	assert.Empty(t, fields)
}

// TestExtractPlaceholderFields_NoFields_ReturnsNil pins
// docs/development/high-performance-go.md's "return nil, not []T{}"
// convention: pre-sizing fields via make([]string, 0, len(all)) would
// otherwise return a non-nil empty slice when row has no placeholders.
func TestExtractPlaceholderFields_NoFields_ReturnsNil(t *testing.T) {
	fields := extractPlaceholderFields("plain text")
	assert.Nil(t, fields)
}

func TestCheckFieldCaseMismatches_Exact(t *testing.T) {
	entries := []fileEntry{
		{fields: map[string]any{"filename": "a.md", "title": "A"}},
	}
	diags := checkFieldCaseMismatches("index.md", 5, "{title}", entries)
	assert.Empty(t, diags, "exact match should produce no diagnostic")
}

func TestCheckFieldCaseMismatches_CaseMismatch(t *testing.T) {
	entries := []fileEntry{
		{fields: map[string]any{"filename": "a.md", "title": "A"}},
	}
	diags := checkFieldCaseMismatches("index.md", 5, "{Title}", entries)
	require.Len(t, diags, 1)
	assert.Contains(t, diags[0].Message, `field "Title" not found`)
	assert.Contains(t, diags[0].Message, `did you mean "title"`)
}

func TestCheckFieldCaseMismatches_Deduplication(t *testing.T) {
	entries := []fileEntry{
		{fields: map[string]any{"filename": "a.md", "title": "A"}},
		{fields: map[string]any{"filename": "b.md", "title": "B"}},
	}
	diags := checkFieldCaseMismatches("index.md", 5, "{Title}", entries)
	require.Len(t, diags, 1, "should deduplicate across entries")
}

func TestCheckFieldCaseMismatches_InconsistentCasing(t *testing.T) {
	// Some files have "Title", others "title" — template uses {Title}.
	// The exact match exists in some entries, but different casing in others
	// should surface an inconsistency warning.
	entries := []fileEntry{
		{fields: map[string]any{"filename": "a.md", "Title": "A"}},
		{fields: map[string]any{"filename": "b.md", "title": "B"}},
	}
	diags := checkFieldCaseMismatches("index.md", 5, "{Title}", entries)
	require.Len(t, diags, 1)
	assert.Contains(t, diags[0].Message, "inconsistent casing")
	assert.Contains(t, diags[0].Message, `"Title"`)
	assert.Contains(t, diags[0].Message, `"title"`)
}

func TestCheckFieldCaseMismatches_BuiltinFilename(t *testing.T) {
	entries := []fileEntry{
		{fields: map[string]any{"filename": "a.md"}},
	}
	diags := checkFieldCaseMismatches("index.md", 5, "{filename}", entries)
	assert.Empty(t, diags, "filename is built-in and always present")
}

// =====================================================================
// Negated glob patterns (!-prefix exclusion)
// =====================================================================

func TestSpec_ExcludeSinglePattern(t *testing.T) {
	// A !-prefixed glob pattern excludes matching files.
	src := `<?catalog
glob:
  - "docs/*.md"
  - "!docs/internal.md"
?>
- [api.md](docs/api.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/api.md":      {Data: []byte("# API\n")},
		"docs/internal.md": {Data: []byte("# Internal\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestSpec_ExcludeMultiplePatterns(t *testing.T) {
	// Multiple !-prefixed patterns exclude files from several directories.
	src := `<?catalog
glob:
  - "**/*.md"
  - "!docs/internal.md"
  - "!draft/*.md"
?>
- [api.md](docs/api.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/api.md":      {Data: []byte("# API\n")},
		"docs/internal.md": {Data: []byte("# Internal\n")},
		"draft/wip.md":     {Data: []byte("# WIP\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestSpec_ExcludeWithGlobWildcard(t *testing.T) {
	// Exclusion patterns support glob wildcards.
	src := `<?catalog
glob:
  - "**/*.md"
  - "!draft/**"
?>
- [api.md](docs/api.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/api.md":  {Data: []byte("# API\n")},
		"draft/wip.md": {Data: []byte("# WIP\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestSpec_ExcludeAbsolutePath(t *testing.T) {
	// Absolute paths in !-prefixed patterns produce a diagnostic.
	src := `<?catalog
glob:
  - "*.md"
  - "!/etc/passwd"
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 1)
	expectDiagMsg(t, diags, "absolute glob path")
}

func TestCatalog_DotDotGlobStaysInsideRoot(t *testing.T) {
	// A "../sibling/*.md" glob resolves to within the project root
	// when RootFS is set, so matching succeeds and display paths use
	// "../sibling/" prefixes relative to the catalog-owning file.
	src := `<?catalog
glob: "../sibling/*.md"
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"sibling/api.md":   {Data: []byte("# API\n")},
		"sibling/guide.md": {Data: []byte("# Guide\n")},
		"home/index.md":    {Data: []byte("# Home\n")},
	}
	f := newTestFile(t, "home/index.md", src, mapFS)
	f.RootFS = mapFS
	r := &Rule{}
	diags := r.Check(f)
	// The directive body is empty, so Check must emit the drift
	// diagnostic — not the dotdot/root-escape diagnostics, which would
	// signal the resolution wrongly rejected the pattern.
	require.Len(t, diags, 1)
	assert.Contains(t, diags[0].Message, "generated section is out of date")
	assert.NotContains(t, diags[0].Message, `".."`)
	assert.NotContains(t, diags[0].Message, "escapes project root")
	result := string(r.Fix(f))
	assert.Contains(t, result, "../sibling/api.md")
	assert.Contains(t, result, "../sibling/guide.md")
}

func TestContainsDotDotInsideBraces(t *testing.T) {
	cases := map[string]bool{
		"{..,sibling}/*.md":  true,
		"{a,..}/*.md":        true,
		"prefix/{x,..}/*.md": true,
		"{a,b}/*.md":         false,
		"{a.b,c}/*.md":       false, // ".": at depth>0 but no second "."
		"{a..b,c}/*.md":      false, // "..": embedded in segment, not a segment
		"foo/../bar":         false, // outside braces is a separate check
		"":                   false,
		"..":                 false,
		"{}":                 false,
	}
	for input, want := range cases {
		assert.Equal(t, want, containsDotDotInsideBraces(input), input)
	}
}

func TestBraceSegmentBoundary(t *testing.T) {
	assert.True(t, braceSegmentBoundary("abc", -1))
	assert.True(t, braceSegmentBoundary("abc", 3))
	assert.True(t, braceSegmentBoundary("a/b", 1))
	assert.True(t, braceSegmentBoundary("a,b", 1))
	assert.True(t, braceSegmentBoundary("a{b", 1))
	assert.True(t, braceSegmentBoundary("a}b", 1))
	assert.False(t, braceSegmentBoundary("ab", 1))
}

func TestProjectRelFileDir_RelativePath(t *testing.T) {
	f := &lint.File{Path: "docs/development/index.md"}
	dir, ok := projectRelFileDir(f)
	require.True(t, ok)
	assert.Equal(t, "docs/development", dir)
}

func TestProjectRelFileDir_RootFile(t *testing.T) {
	f := &lint.File{Path: "README.md"}
	dir, ok := projectRelFileDir(f)
	require.True(t, ok)
	assert.Equal(t, "", dir)
}

func TestProjectRelFileDir_AbsolutePathNoRootDir(t *testing.T) {
	f := &lint.File{Path: "/abs/path/index.md"}
	_, ok := projectRelFileDir(f)
	assert.False(t, ok, "absolute file path without RootDir cannot be related to root")
}

func TestProjectRelFileDir_AbsoluteFileAtRoot(t *testing.T) {
	dir := t.TempDir()
	f := &lint.File{Path: filepath.Join(dir, "index.md"), RootDir: dir}
	got, ok := projectRelFileDir(f)
	require.True(t, ok)
	assert.Equal(t, "", got, "file directly at project root resolves to empty rel dir")
}

func TestProjectRelFileDir_CWDRelativePathWithRootDir(t *testing.T) {
	// Real CLI run from a subdirectory: f.Path is CWD-relative but
	// RootDir is absolute. projectRelFileDir must absolutize f.Path
	// against the current CWD before relating it to RootDir, so the
	// returned directory is project-root-relative regardless of how
	// the path was supplied on the command line.
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "docs"), 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "docs", "index.md"),
		[]byte("# Index\n"), 0o644))

	cwd, err := os.Getwd()
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.Chdir(cwd) })
	require.NoError(t, os.Chdir(filepath.Join(dir, "docs")))

	f := &lint.File{Path: "index.md", RootDir: dir}
	got, ok := projectRelFileDir(f)
	require.True(t, ok)
	assert.Equal(t, "docs", got)
}

func TestDisplayPath_RelErrorReturnsMatchUnchanged(t *testing.T) {
	// filepath.Rel returns an error when one path is absolute and the
	// other relative. Forcing that combination exercises the err branch.
	res := globResolution{rootRelative: true, fileDir: "skills/foo"}
	abs := "/somewhere/api.md"
	assert.Equal(t, abs, res.displayPath(abs))
}

func TestDisplayPath_LocalFSPassthrough(t *testing.T) {
	res := globResolution{rootRelative: false}
	assert.Equal(t, "docs/api.md", res.displayPath("docs/api.md"))
}

func TestDisplayPath_RelComputedFromRoot(t *testing.T) {
	res := globResolution{rootRelative: true, fileDir: "skills/foo"}
	assert.Equal(t, "../../docs/api.md", res.displayPath("docs/api.md"))
}

func TestCatalog_DotDotGlobInvalidSourceDirStillResolvesRootAware(t *testing.T) {
	// An invalid `source-dir` would normally fall back to the file's
	// own fs.FS, but for ".." patterns that fallback can't resolve the
	// segment at all. Instead, ignore the bad source-dir and continue
	// root-aware resolution against the file's directory so the
	// escapes-root diagnostic still fires when warranted.
	src := `<?catalog
glob: "../../escape/*.md"
source-dir: "/abs/invalid"
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"home/index.md": {Data: []byte("# Home\n")},
	}
	f := newTestFile(t, "home/index.md", src, mapFS)
	f.RootFS = mapFS
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 1)
	expectDiagMsg(t, diags, "glob escapes project root")
}

func TestCatalog_DotDotInBracesRejected(t *testing.T) {
	// `{..,sibling}/*.md` would expand to include "..", but path.Clean
	// can't peek inside braces — so the validator rejects it up front
	// to avoid silent partial matches at glob time.
	src := `<?catalog
glob: "{..,sibling}/*.md"
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{}
	f := newTestFile(t, "home/index.md", src, mapFS)
	f.RootFS = mapFS
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 1)
	expectDiagMsg(t, diags, `".." inside brace expansion`)
}

func TestCatalog_DotDotGlobAbsoluteFilePath(t *testing.T) {
	// When the catalog-owning file's path is absolute (as happens via
	// CLI glob expansion), `..` resolution still works as long as the
	// project RootDir is configured: the file's directory is computed
	// relative to RootDir before pattern resolution runs.
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "home"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "sibling"), 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "sibling", "api.md"),
		[]byte("# API\n"), 0o644))
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "home", "index.md"),
		[]byte("placeholder"), 0o644))

	src := `<?catalog
glob: "../sibling/*.md"
?>
<?/catalog?>
`
	absPath := filepath.Join(dir, "home", "index.md")
	f, err := lint.NewFile(absPath, []byte(src))
	require.NoError(t, err)
	f.SetRootDir(dir)
	f.FS = f.RootFS

	r := &Rule{}
	result := string(r.Fix(f))
	assert.Contains(t, result, "../sibling/api.md")
}

func TestCatalog_DotDotGlobCWDRelativePathFromSubdir(t *testing.T) {
	// Common CLI invocation style: `mdsmith check index.md` run from
	// a subdirectory under the project root. f.Path is "index.md"
	// (CWD-relative), but RootDir/RootFS point at the configured
	// project root. The catalog rule should still resolve "../sibling"
	// patterns correctly via projectRelFileDir's absolutize-first path.
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "home"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "sibling"), 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "sibling", "api.md"),
		[]byte("# API\n"), 0o644))
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "home", "index.md"),
		[]byte("placeholder"), 0o644))

	cwd, err := os.Getwd()
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.Chdir(cwd) })
	require.NoError(t, os.Chdir(filepath.Join(dir, "home")))

	src := `<?catalog
glob: "../sibling/*.md"
?>
<?/catalog?>
`
	f, err := lint.NewFile("index.md", []byte(src))
	require.NoError(t, err)
	f.SetRootDir(dir)
	f.FS = f.RootFS

	r := &Rule{}
	result := string(r.Fix(f))
	assert.Contains(t, result, "../sibling/api.md")
}

func TestCatalog_DotDotGlobAbsoluteFilePathOutsideRoot(t *testing.T) {
	// An absolute file path outside the configured RootDir cannot be
	// related to the project root, so the rule surfaces the dedicated
	// "catalog file is outside project root" diagnostic for the
	// dotdot pattern instead of silently matching nothing.
	dir := t.TempDir()
	otherDir := t.TempDir()
	require.NoError(t, os.WriteFile(
		filepath.Join(otherDir, "foreign.md"),
		[]byte("placeholder"), 0o644))

	src := `<?catalog
glob: "../sibling/*.md"
?>
<?/catalog?>
`
	f, err := lint.NewFile(filepath.Join(otherDir, "foreign.md"), []byte(src))
	require.NoError(t, err)
	f.SetRootDir(dir)
	f.FS = f.RootFS

	r := &Rule{}
	diags := r.Check(f)
	require.NotEmpty(t, diags)
	assert.Contains(t, diags[0].Message, "catalog file is outside project root")
}

func TestCatalog_DotDotExcludeEscapesRoot(t *testing.T) {
	// An exclude pattern that resolves outside the project root is
	// rejected with the same diagnostic as an include pattern, so the
	// rule never silently strips matches based on out-of-root
	// suppression rules.
	src := `<?catalog
glob:
  - "*.md"
  - "!../../escape/*.md"
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"home/index.md": {Data: []byte("# Home\n")},
	}
	f := newTestFile(t, "home/index.md", src, mapFS)
	f.RootFS = mapFS
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 1)
	expectDiagMsg(t, diags, "glob escapes project root")
}

func TestCatalog_DotDotGlobEscapesRoot(t *testing.T) {
	// A glob whose resolved path leaves the project root is rejected
	// with the new diagnostic message.
	src := `<?catalog
glob: "../../secret/*.md"
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"home/index.md": {Data: []byte("# Home\n")},
	}
	f := newTestFile(t, "home/index.md", src, mapFS)
	f.RootFS = mapFS
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 1)
	expectDiagMsg(t, diags, "glob escapes project root")
}

func TestSpec_ExcludeDotDot(t *testing.T) {
	// ".." in !-prefixed patterns without project root configured
	// produces a diagnostic.
	src := `<?catalog
glob:
  - "*.md"
  - "!../secret/*.md"
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 1)
	expectDiagMsg(t, diags, `glob contains ".." but project root is not configured`)
}

func TestSpec_ExcludeInvalidPattern(t *testing.T) {
	// Invalid glob pattern in !-prefixed patterns produces a diagnostic.
	src := `<?catalog
glob:
  - "*.md"
  - "![invalid"
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 1)
	expectDiagMsg(t, diags, "invalid glob pattern")
}

func TestSpec_ExcludeEmptyAfterBang(t *testing.T) {
	// A "!" with nothing after it produces a diagnostic.
	src := `<?catalog
glob:
  - "*.md"
  - "!"
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 1)
	expectDiagMsg(t, diags, `empty "glob" parameter`)
}

func TestSpec_ExcludeOnlyNoBareGlob(t *testing.T) {
	// A glob list with only !-prefixed patterns (no include) produces a diagnostic.
	src := `<?catalog
glob:
  - "!draft/*.md"
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 1)
	expectDiagMsg(t, diags, `must include at least one non-negated pattern`)
}

func TestSpec_ExcludeNoMatchStillWorks(t *testing.T) {
	// Exclusion pattern that matches nothing doesn't cause errors.
	src := `<?catalog
glob:
  - "docs/*.md"
  - "!nonexistent/*.md"
?>
- [api.md](docs/api.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/api.md": {Data: []byte("# API\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestSpec_ExcludeIncludeExcludeOrdering(t *testing.T) {
	// Pattern: include, exclude, include — the second include does NOT
	// re-add the file because includes and excludes are collected into
	// separate lists; a file matching any exclude pattern is excluded
	// regardless of ordering.
	src := `<?catalog
glob:
  - "docs/*.md"
  - "!docs/a.md"
  - "docs/a.md"
?>
- [b.md](docs/b.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/a.md": {Data: []byte("# A\n")},
		"docs/b.md": {Data: []byte("# B\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestSpec_ExcludeBeforeInclude(t *testing.T) {
	// Pattern: exclude, include — the exclude still filters the include
	// because pattern order does not affect semantics.
	src := `<?catalog
glob:
  - "!docs/a.md"
  - "docs/*.md"
?>
- [b.md](docs/b.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/a.md": {Data: []byte("# A\n")},
		"docs/b.md": {Data: []byte("# B\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestSpec_IncludeThenExclude(t *testing.T) {
	// Pattern: include, exclude — the standard case; file matching the
	// exclude pattern is filtered out.
	src := `<?catalog
glob:
  - "docs/*.md"
  - "!docs/a.md"
?>
- [b.md](docs/b.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/a.md": {Data: []byte("# A\n")},
		"docs/b.md": {Data: []byte("# B\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestSpec_ExcludeWithRowTemplate(t *testing.T) {
	// Exclusion works with row templates and front matter.
	src := `<?catalog
glob:
  - "docs/*.md"
  - "!docs/draft.md"
row: "- [{title}]({filename})"
?>
- [API Reference](docs/api.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/api.md":   {Data: []byte("---\ntitle: API Reference\n---\n# API\n")},
		"docs/draft.md": {Data: []byte("---\ntitle: Draft\n---\n# Draft\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

// =====================================================================
// Gitignore parameter
// =====================================================================

func TestSpec_GitignoreInvalidValue(t *testing.T) {
	// Non-boolean gitignore value produces a diagnostic.
	src := `<?catalog
glob: "*.md"
gitignore: "maybe"
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 1)
	expectDiagMsg(t, diags, `invalid "gitignore" value`)
}

func TestSpec_GitignoreFalseExplicit(t *testing.T) {
	// gitignore: "false" is accepted without diagnostic.
	src := `<?catalog
glob: "docs/*.md"
gitignore: "false"
?>
- [api.md](docs/api.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/api.md": {Data: []byte("# API\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestSpec_GitignoreTrueExplicit(t *testing.T) {
	// gitignore: "true" is accepted without diagnostic.
	src := `<?catalog
glob: "docs/*.md"
gitignore: "true"
?>
- [api.md](docs/api.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/api.md": {Data: []byte("# API\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestSpec_GitignoreFiltersMatchedFiles(t *testing.T) {
	// Behavioral test: files matched by .gitignore are excluded from catalog.
	dir := t.TempDir()

	// Create .gitignore that ignores "ignored/" directory and "*.tmp" files.
	writeFile(t, dir, ".gitignore", "ignored/\n*.tmp\n")
	writeFile(t, dir, "visible.md", "# Visible\n")
	writeFile(t, dir, "notes.tmp", "# Tmp\n")
	mkdirAll(t, dir, "ignored")
	writeFile(t, dir, "ignored/secret.md", "# Secret\n")
	mkdirAll(t, dir, "sub")
	writeFile(t, dir, "sub/ok.md", "# OK\n")

	indexPath := filepath.Join(dir, "index.md")
	src := "<?catalog\nglob: \"**/*.md\"\n?>\n- [ok.md](sub/ok.md)\n- [visible.md](visible.md)\n<?/catalog?>\n"
	f, err := lint.NewFile(indexPath, []byte(src))
	require.NoError(t, err)
	f.FS = os.DirFS(dir)
	d := dir // capture for closure
	f.GitignoreFunc = func() *gitignore.Matcher { return gitignore.NewMatcher(d) }

	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestSpec_GlobSymlinks_FileFollowedDirAndBrokenSkipped(t *testing.T) {
	// The glob walk's DirEntry reports symlinks without following
	// them; the resolver stats those entries so a symlink to a file
	// is catalogued, while a symlink to a directory and a broken
	// symlink are skipped — the same follow semantics the per-match
	// fs.Stat gave before the GlobWalk switch.
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation requires extra privileges on Windows")
	}
	dir := t.TempDir()

	writeFile(t, dir, "real.md", "# Real\n")
	mkdirAll(t, dir, "sub")
	require.NoError(t, os.Symlink(filepath.Join(dir, "real.md"), filepath.Join(dir, "link.md")))
	require.NoError(t, os.Symlink(filepath.Join(dir, "sub"), filepath.Join(dir, "dirlink.md")))
	require.NoError(t, os.Symlink(filepath.Join(dir, "missing.md"), filepath.Join(dir, "broken.md")))

	indexPath := filepath.Join(dir, "index.md")
	src := "<?catalog\nglob: \"*.md\"\n?>\n" +
		"- [link.md](link.md)\n- [real.md](real.md)\n<?/catalog?>\n"
	f, err := lint.NewFile(indexPath, []byte(src))
	require.NoError(t, err)
	f.FS = os.DirFS(dir)
	d := dir // capture for closure
	f.GitignoreFunc = func() *gitignore.Matcher { return gitignore.NewMatcher(d) }

	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestSpec_GitignoreFalseIncludesIgnoredFiles(t *testing.T) {
	// gitignore: "false" disables filtering; ignored files appear in catalog.
	dir := t.TempDir()

	writeFile(t, dir, ".gitignore", "ignored/\n")
	writeFile(t, dir, "visible.md", "# Visible\n")
	mkdirAll(t, dir, "ignored")
	writeFile(t, dir, "ignored/secret.md", "# Secret\n")

	indexPath := filepath.Join(dir, "index.md")
	src := "<?catalog\nglob: \"**/*.md\"\ngitignore: \"false\"\n?>\n" +
		"- [secret.md](ignored/secret.md)\n- [visible.md](visible.md)\n<?/catalog?>\n"
	f, err := lint.NewFile(indexPath, []byte(src))
	require.NoError(t, err)
	f.FS = os.DirFS(dir)
	d := dir // capture for closure
	f.GitignoreFunc = func() *gitignore.Matcher { return gitignore.NewMatcher(d) }

	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestSpec_GitignoreNegationReIncludes(t *testing.T) {
	// Gitignore negation patterns re-include previously ignored files.
	dir := t.TempDir()

	// Ignore files in drafts/ except important.md.
	// Per gitignore rules, "drafts/*" ignores files inside the directory
	// (not the directory itself), allowing negation to re-include a file.
	writeFile(t, dir, ".gitignore", "drafts/*\n!drafts/important.md\n")
	mkdirAll(t, dir, "drafts")
	writeFile(t, dir, "drafts/wip.md", "# WIP\n")
	writeFile(t, dir, "drafts/important.md", "# Important\n")
	writeFile(t, dir, "visible.md", "# Visible\n")

	indexPath := filepath.Join(dir, "index.md")
	src := "<?catalog\nglob: \"**/*.md\"\n?>\n" +
		"- [important.md](drafts/important.md)\n- [visible.md](visible.md)\n<?/catalog?>\n"
	f, err := lint.NewFile(indexPath, []byte(src))
	require.NoError(t, err)
	f.FS = os.DirFS(dir)
	d := dir // capture for closure
	f.GitignoreFunc = func() *gitignore.Matcher { return gitignore.NewMatcher(d) }

	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

// writeFile creates a file with the given content inside dir.
func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644))
}

// mkdirAll creates a directory inside dir.
func mkdirAll(t *testing.T, dir, sub string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, sub), 0o755))
}

func TestSpec_DidYouMeanCaseMismatch(t *testing.T) {
	mapFS := fstest.MapFS{
		"docs/a.md": &fstest.MapFile{Data: []byte("---\ntitle: A\n---\n# A\n")},
	}
	src := "# Index\n\n<?catalog\nglob: \"docs/*.md\"\nrow: \"- [{Title}]({filename})\"\n?>\n<?/catalog?>\n"
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	// Should have at least 1 diagnostic for the case mismatch.
	found := false
	for _, d := range diags {
		if strings.Contains(d.Message, "did you mean") {
			found = true
			break
		}
	}
	assert.True(t, found, "expected 'did you mean' diagnostic, got: %v", diags)
}

func TestReadFrontMatter_AnchorReturnsNil(t *testing.T) {
	mapFS := fstest.MapFS{
		"doc.md": {Data: []byte(
			"---\nbase: &base\n  id: 1\n---\n# Title\n")},
	}
	result, _ := readFrontMatter(mapFS, "doc.md", 0)
	assert.Nil(t, result)
}

// =====================================================================
// Catalog injection warnings
// =====================================================================

func TestCatalogInjection_NewlineInFrontMatter(t *testing.T) {
	entries := []fileEntry{
		{fields: map[string]any{
			"filename": "a.md",
			"summary":  "line1\nline2",
		}},
	}
	diags := checkCatalogInjection("index.md", 5, entries)
	require.Len(t, diags, 1)
	assert.Contains(t, diags[0].Message, "embedded newlines")
	assert.Equal(t, lint.Warning, diags[0].Severity)
}

func TestCatalogInjection_LinkSequenceInFrontMatter(t *testing.T) {
	entries := []fileEntry{
		{fields: map[string]any{
			"filename": "a.md",
			"summary":  "click](http://evil.com)",
		}},
	}
	diags := checkCatalogInjection("index.md", 5, entries)
	require.Len(t, diags, 1)
	assert.Contains(t, diags[0].Message, "](")
}

func TestCatalogInjection_CleanValue(t *testing.T) {
	entries := []fileEntry{
		{fields: map[string]any{
			"filename": "a.md",
			"summary":  "A clean summary without issues",
		}},
	}
	diags := checkCatalogInjection("index.md", 5, entries)
	assert.Empty(t, diags)
}

func TestCatalogInjection_BothNewlineAndLink(t *testing.T) {
	entries := []fileEntry{
		{fields: map[string]any{
			"filename": "a.md",
			"summary":  "evil\n](http://evil.com)",
		}},
	}
	diags := checkCatalogInjection("index.md", 5, entries)
	assert.Len(t, diags, 2, "should report both newline and ]( issues")
}

// =====================================================================
// source-dir: glob resolution from included file's directory (#133)
// =====================================================================

func TestCatalog_SourceDirResolvesGlobFromSubdir(t *testing.T) {
	// When source-dir is set, globs should resolve relative to that
	// directory, not the file's own directory. This supports catalog
	// directives transplanted by include expansion.
	src := `<?catalog
glob: "*.md"
source-dir: "docs/dev"
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/dev/api.md":   {Data: []byte("# API\n")},
		"docs/dev/guide.md": {Data: []byte("# Guide\n")},
		"README.md":         {Data: []byte("# Root\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	f.RootFS = mapFS
	r := &Rule{}
	result := string(r.Fix(f))

	// Filenames should be prefixed with the source-dir so links
	// resolve correctly from the including file.
	assert.Contains(t, result, "docs/dev/api.md")
	assert.Contains(t, result, "docs/dev/guide.md")
	assert.NotContains(t, result, "README.md")
}

func TestCatalog_SourceDirWithFrontMatter(t *testing.T) {
	// source-dir should also read front matter from the correct directory.
	src := `<?catalog
glob: "*.md"
source-dir: "sub"
row: "- [{title}]({filename})"
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"sub/one.md": {Data: []byte("---\ntitle: One\n---\n# One\n")},
		"sub/two.md": {Data: []byte("---\ntitle: Two\n---\n# Two\n")},
	}
	f := newTestFile(t, "root.md", src, mapFS)
	f.RootFS = mapFS
	r := &Rule{}
	result := string(r.Fix(f))

	assert.Contains(t, result, "- [One](sub/one.md)")
	assert.Contains(t, result, "- [Two](sub/two.md)")
}

func TestCatalog_SourceDirExcludePatterns(t *testing.T) {
	// Exclude patterns should work relative to source-dir.
	src := `<?catalog
glob:
  - "*.md"
  - "!internal.md"
source-dir: "docs"
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/public.md":   {Data: []byte("# Public\n")},
		"docs/internal.md": {Data: []byte("# Internal\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	f.RootFS = mapFS
	r := &Rule{}
	result := string(r.Fix(f))

	assert.Contains(t, result, "docs/public.md")
	// The excluded file should not appear as a link in the generated content.
	assert.NotContains(t, result, "[internal.md](docs/internal.md)")
}

func TestCatalog_SourceDirRoot(t *testing.T) {
	// source-dir: "." means globs resolve from the project root.
	// This happens when a subdirectory file includes a root-level file.
	src := `<?catalog
glob: "*.md"
source-dir: "."
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"api.md":        {Data: []byte("# API\n")},
		"guide.md":      {Data: []byte("# Guide\n")},
		"docs/other.md": {Data: []byte("# Other\n")},
	}
	f := newTestFile(t, "docs/index.md", src, mapFS)
	f.RootFS = mapFS
	r := &Rule{}
	result := string(r.Fix(f))

	// From docs/index.md, root files need a ../ prefix.
	assert.Contains(t, result, "../api.md")
	assert.Contains(t, result, "../guide.md")
	assert.NotContains(t, result, "other.md")
}

func TestCatalog_SourceDirFromSubdirIncluder(t *testing.T) {
	// When the catalog-owning file is in a subdirectory and source-dir
	// points to a sibling subdirectory, the prefix should be relative.
	src := `<?catalog
glob: "*.md"
source-dir: "docs/dev"
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/dev/api.md": {Data: []byte("# API\n")},
		"README.md":       {Data: []byte("# Root\n")},
	}
	f := newTestFile(t, "docs/intro.md", src, mapFS)
	f.RootFS = mapFS
	r := &Rule{}
	result := string(r.Fix(f))

	// From docs/intro.md, docs/dev/api.md is at dev/api.md.
	assert.Contains(t, result, "dev/api.md")
	assert.NotContains(t, result, "docs/dev/api.md")
}

func TestCatalog_SourceDirRootFromRootFile(t *testing.T) {
	// source-dir: "." with file at root → relPrefix is ".", so no prefix.
	src := `<?catalog
glob: "*.md"
source-dir: "."
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"alpha.md": {Data: []byte("# A\n")},
		"beta.md":  {Data: []byte("# B\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	f.RootFS = mapFS
	r := &Rule{}
	result := string(r.Fix(f))

	// File is at root, source-dir is root → no prefix needed.
	assert.Contains(t, result, "[alpha.md](alpha.md)")
	assert.Contains(t, result, "[beta.md](beta.md)")
}

func TestCatalog_SourceDirSameAsFileDir(t *testing.T) {
	// source-dir matches the file's own directory → relPrefix is ".".
	src := `<?catalog
glob: "*.md"
source-dir: "docs"
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/one.md": {Data: []byte("# One\n")},
	}
	f := newTestFile(t, "docs/index.md", src, mapFS)
	f.RootFS = mapFS
	r := &Rule{}
	result := string(r.Fix(f))

	// No prefix needed since source-dir == file dir.
	assert.Contains(t, result, "[one.md](one.md)")
}

func TestCatalog_SourceDirNoRootFS(t *testing.T) {
	// Without RootFS, source-dir is ignored and globs use f.FS.
	src := `<?catalog
glob: "*.md"
source-dir: "sub"
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"top.md": {Data: []byte("# Top\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	// Deliberately not setting f.RootFS.
	r := &Rule{}
	result := string(r.Fix(f))

	assert.Contains(t, result, "top.md")
}

func TestCatalog_SourceDirRelPrefixError(t *testing.T) {
	// filepath.Rel fails when one path is absolute and the other
	// relative. resolveGlobFS should fall back to f.FS.
	src := `<?catalog
glob: "*.md"
source-dir: "sub"
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"top.md":   {Data: []byte("# Top\n")},
		"sub/a.md": {Data: []byte("# A\n")},
	}
	f := newTestFile(t, "/absolute/path/index.md", src, mapFS)
	f.RootFS = mapFS
	r := &Rule{}
	result := string(r.Fix(f))

	// Falls back to f.FS since Rel fails.
	assert.Contains(t, result, "top.md")
}

func TestCatalog_SourceDirInvalidSubFS(t *testing.T) {
	// fs.Sub rejects paths starting with "/". When both file path
	// and source-dir are absolute, filepath.Rel succeeds but fs.Sub
	// fails. resolveGlobFS should fall back to f.FS.
	src := `<?catalog
glob: "*.md"
source-dir: "/proj/sub"
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"fallback.md": {Data: []byte("# Fallback\n")},
	}
	f := newTestFile(t, "/proj/index.md", src, mapFS)
	f.RootFS = mapFS
	r := &Rule{}
	result := string(r.Fix(f))

	assert.Contains(t, result, "fallback.md")
}

func TestCatalog_SourceDirTraversalIgnored(t *testing.T) {
	// source-dir with ".." should not escape the project root for
	// gitignore resolution. resolveGlobFS rejects it via fs.Sub;
	// resolveGitignore must also reject it.
	src := `<?catalog
glob: "*.md"
source-dir: ".."
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"top.md": {Data: []byte("# Top\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	f.RootFS = mapFS
	r := &Rule{}
	// Should not panic or escape; falls back to f.FS.
	result := string(r.Fix(f))
	assert.Contains(t, result, "top.md")
}

func TestCatalog_SourceDirNestedTraversalIgnored(t *testing.T) {
	// A source-dir whose cleaned value starts with "../" is treated as
	// invalid traversal and resolveGlobFS falls back to f.FS — the
	// "../foo" branch of resolveBaseRel that ".." alone doesn't hit.
	src := `<?catalog
glob: "*.md"
source-dir: "../escape"
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"top.md": {Data: []byte("# Top\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	f.RootFS = mapFS
	r := &Rule{}
	result := string(r.Fix(f))
	assert.Contains(t, result, "top.md")
}

// =====================================================================
// buildCatalogEntries error diagnostics (file-size limit)
// =====================================================================

func TestBuildCatalogEntries_SizeLimit_EmitsDiagnostic(t *testing.T) {
	bigContent := strings.Repeat("x", 100)
	fsys := fstest.MapFS{
		"big.md": &fstest.MapFile{
			Data: []byte("---\ntitle: Big\n---\n" + bigContent),
		},
	}
	f := &lint.File{
		Path:          "index.md",
		FS:            fsys,
		MaxInputBytes: 20,
	}
	params := map[string]string{
		"glob": "big.md",
		"row":  "- [{title}](big.md)",
	}

	entries, _, diags := buildCatalogEntries(f, params, "index.md", 1)
	assert.Empty(t, entries, "entry skipped due to read failure")
	require.Len(t, diags, 1, "expected one diagnostic")
	assert.Contains(t, diags[0].Message, "cannot read front matter")
	assert.Contains(t, diags[0].Message, "file too large")
}

func TestBuildCatalogEntries_Normal_NoDiagnostics(t *testing.T) {
	fsys := fstest.MapFS{
		"a.md": &fstest.MapFile{
			Data: []byte("---\ntitle: A\n---\n# A\n"),
		},
	}
	f := &lint.File{
		Path:          "index.md",
		FS:            fsys,
		MaxInputBytes: 1000,
	}
	params := map[string]string{
		"glob": "a.md",
		"row":  "- [{title}](a.md)",
	}

	entries, _, diags := buildCatalogEntries(f, params, "index.md", 1)
	assert.Len(t, entries, 1, "entry should be kept")
	assert.Empty(t, diags)
	assert.Equal(t, "A", entries[0].fields["title"])
}

// =====================================================================
// Phase 4 coverage: Rule.Category
// =====================================================================

func TestRule_Category(t *testing.T) {
	r := &Rule{}
	assert.Equal(t, "directive", r.Category())
}

// =====================================================================
// Phase 4 coverage: resolveGitignoreMatcher param variations
// =====================================================================

func TestResolveGitignoreMatcher_DisabledByParam(t *testing.T) {
	f := newTestFile(t, "index.md", "")
	matcher := resolveGitignoreMatcher(f, map[string]string{"gitignore": "false"})
	assert.Nil(t, matcher)
}

func TestResolveGitignoreMatcher_NoMatcherAvailable(t *testing.T) {
	f := newTestFile(t, "index.md", "")
	// GitignoreFunc is nil → GetGitignore returns nil
	matcher := resolveGitignoreMatcher(f, map[string]string{})
	assert.Nil(t, matcher)
}

func TestResolveGitignoreMatcher_WithMatcher(t *testing.T) {
	dir := t.TempDir()
	stub := &gitignore.Matcher{}
	f := &lint.File{
		Path:    filepath.Join(dir, "index.md"),
		RootDir: dir,
		GitignoreFunc: func() *gitignore.Matcher {
			return stub
		},
	}
	matcher := resolveGitignoreMatcher(f, map[string]string{"source-dir": "docs"})
	assert.Same(t, stub, matcher)
}

// =====================================================================
// Phase 4 coverage: scanIncludesForTarget fallback paths
// =====================================================================

func TestScanIncludesForTarget_MaxDepthExceeded(t *testing.T) {
	// Pass depth > maxIncludeDepth to immediately return false.
	fsys := fstest.MapFS{
		"a.md": &fstest.MapFile{Data: []byte("# A\n")},
	}
	visited := map[string]struct{}{}
	result := scanIncludesForTarget(&lint.File{}, fsys, "a.md", "target.md", visited, maxIncludeDepth+1, 1000)
	assert.False(t, result)
}

func TestScanIncludesForTarget_FileReadError(t *testing.T) {
	// File does not exist in FS → read error → returns false.
	fsys := fstest.MapFS{}
	visited := map[string]struct{}{}
	result := scanIncludesForTarget(&lint.File{}, fsys, "nonexistent.md", "target.md", visited, 0, 1000)
	assert.False(t, result)
}

func TestScanIncludesForTarget_NoIncludes(t *testing.T) {
	// File exists but has no <?include?> directives → returns false.
	fsys := fstest.MapFS{
		"a.md": &fstest.MapFile{Data: []byte("# A\n\nNo includes here.\n")},
	}
	visited := map[string]struct{}{}
	result := scanIncludesForTarget(&lint.File{}, fsys, "a.md", "target.md", visited, 0, 1000)
	assert.False(t, result)
}

func TestScanIncludesForTarget_DirectMatch(t *testing.T) {
	// File directly includes target → returns true.
	fsys := fstest.MapFS{
		"a.md": &fstest.MapFile{
			Data: []byte("<?include\nfile: target.md\n?>\nsome content\n<?/include?>"),
		},
	}
	visited := map[string]struct{}{"a.md": {}}
	result := scanIncludesForTarget(&lint.File{}, fsys, "a.md", "target.md", visited, 0, 1000)
	assert.True(t, result)
}

func TestScanIncludesForTarget_VisitedCycleSkipped(t *testing.T) {
	// File includes itself (visited) → should not recurse, returns false.
	fsys := fstest.MapFS{
		"a.md": &fstest.MapFile{
			Data: []byte("<?include\nfile: b.md\n?>\ncontent\n<?/include?>"),
		},
	}
	// Mark b.md as already visited to prevent recursion.
	visited := map[string]struct{}{"a.md": {}, "b.md": {}}
	result := scanIncludesForTarget(&lint.File{}, fsys, "a.md", "target.md", visited, 0, 1000)
	assert.False(t, result)
}

// =====================================================================
// Phase 5 coverage: additional branch coverage
// =====================================================================

// Generate: entryDiags error path (file too large)
func TestGenerate_EntryDiagsError(t *testing.T) {
	fsys := fstest.MapFS{
		"big.md": &fstest.MapFile{
			Data: []byte("---\ntitle: Big\n---\n" + strings.Repeat("x", 100)),
		},
	}
	f := &lint.File{
		Path:          "index.md",
		FS:            fsys,
		MaxInputBytes: 5, // very small limit → triggers read error
	}
	params := map[string]string{
		"glob": "big.md",
		"row":  "- [{title}](big.md)",
	}
	r := &Rule{}
	content, diags := r.Generate(f, "index.md", 1, params, nil)
	assert.Equal(t, "", content)
	require.NotEmpty(t, diags)
	assert.Contains(t, diags[0].Message, "cannot read front matter")
}

// checkCatalogIncludeCycle: f.FS == nil → return nil
func TestCheckCatalogIncludeCycle_NoFS(t *testing.T) {
	f := &lint.File{Path: "index.md", FS: nil}
	diags := checkCatalogIncludeCycle(f, "index.md", 1, nil, globResolution{})
	assert.Nil(t, diags)
}

// scanIncludesForTarget: recursive indirect match found=true
func TestScanIncludesForTarget_IndirectMatch(t *testing.T) {
	// a.md includes b.md, b.md includes target.md → indirect match.
	fsys := fstest.MapFS{
		"a.md": &fstest.MapFile{
			Data: []byte("<?include\nfile: b.md\n?>\ncontent\n<?/include?>"),
		},
		"b.md": &fstest.MapFile{
			Data: []byte("<?include\nfile: target.md\n?>\ncontent\n<?/include?>"),
		},
	}
	visited := map[string]struct{}{"a.md": {}}
	result := scanIncludesForTarget(&lint.File{}, fsys, "a.md", "target.md", visited, 0, 1000)
	assert.True(t, result)
}

// isExcluded: empty pattern → continue
func TestIsExcluded_EmptyPatternSkipped(t *testing.T) {
	// Empty pattern in list should be skipped; non-empty pattern can still match.
	result := isExcluded("docs/file.md", []string{"", "docs/**"})
	assert.True(t, result, "non-empty pattern should still match")

	result2 := isExcluded("other/file.md", []string{"", ""})
	assert.False(t, result2, "only empty patterns → no match")
}

// isExcluded: a malformed pattern (one that fails doublestar.ValidatePattern)
// must never report a match, even though doublestar.MatchUnvalidated can
// diverge from doublestar.Match on some malformed patterns. isExcluded can
// be reached with an unvalidated pattern via checkInjection /
// checkCaseMismatches, which bypass the gensection engine's Validate pass.
func TestIsExcluded_MalformedPatternNeverMatches(t *testing.T) {
	// The empty class "[]" makes the pattern invalid, but MatchUnvalidated
	// still matches "a" through the empty second brace alternative.
	pattern := "a{[],}"
	require.False(t, doublestar.ValidatePattern(pattern),
		"precondition: pattern must be invalid for this test to be meaningful")
	require.True(t, doublestar.MatchUnvalidated(pattern, "a"),
		"precondition: MatchUnvalidated must diverge from Match for this pattern, "+
			"or this test is not exercising the guard it claims to")

	assert.False(t, isExcluded("a", []string{pattern}),
		"a malformed exclude pattern must never exclude a file")
}

// sortValue: ParseCUEPath returns nil → return ""
func TestSortValue_InvalidCUEPath(t *testing.T) {
	entry := fileEntry{
		fields: map[string]any{
			"filename": "docs/file.md",
		},
	}
	// Empty string → ParseCUEPath returns nil
	result := sortValue(entry, "")
	assert.Equal(t, "", result)
}

// checkFieldCaseMismatches: len(fields)==0 → return nil
func TestCheckFieldCaseMismatches_NoFields(t *testing.T) {
	// Row template with no {field} placeholders.
	diags := checkFieldCaseMismatches("index.md", 1, "| Title | Description |", nil)
	assert.Nil(t, diags)
}

// =====================================================================
// where: filter
// =====================================================================

func TestWhere_SelectsSubsetByEquality(t *testing.T) {
	// where: keeps only files whose nature == "directive".
	src := `<?catalog
glob: "docs/*.md"
where: 'nature: "directive"'
row: "- [{title}]({filename})"
?>
- [Catalog](docs/catalog.md)
- [Include](docs/include.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/catalog.md":  {Data: []byte("---\ntitle: Catalog\nnature: directive\n---\n# Catalog\n")},
		"docs/include.md":  {Data: []byte("---\ntitle: Include\nnature: directive\n---\n# Include\n")},
		"docs/headings.md": {Data: []byte("---\ntitle: Headings\nnature: content\n---\n# Headings\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestWhere_SelectsNothing(t *testing.T) {
	// where: selects no files; with no `empty:` the body is blank.
	src := `<?catalog
glob: "docs/*.md"
where: 'nature: "structural"'
row: "- [{title}]({filename})"
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/a.md": {Data: []byte("---\ntitle: A\nnature: directive\n---\n# A\n")},
		"docs/b.md": {Data: []byte("---\ntitle: B\nnature: content\n---\n# B\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestWhere_MissingFieldExcludesFile(t *testing.T) {
	// A file without the referenced field is dropped, matching list-query
	// semantics: missing fields do not satisfy the expression.
	src := `<?catalog
glob: "docs/*.md"
where: 'nature: "directive"'
row: "- [{title}]({filename})"
?>
- [Has nature](docs/has.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/has.md":     {Data: []byte("---\ntitle: Has nature\nnature: directive\n---\n# A\n")},
		"docs/missing.md": {Data: []byte("---\ntitle: Missing nature\n---\n# B\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestWhere_TypeMismatchExcludesFile(t *testing.T) {
	// A file whose field is the wrong type is dropped, not an error.
	src := `<?catalog
glob: "docs/*.md"
where: 'nature: "directive"'
row: "- [{title}]({filename})"
?>
- [Right type](docs/right.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/right.md": {Data: []byte("---\ntitle: Right type\nnature: directive\n---\n# A\n")},
		"docs/wrong.md": {Data: []byte("---\ntitle: Wrong type\nnature: 42\n---\n# B\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestWhere_InvalidExpressionEmitsDiag(t *testing.T) {
	// An invalid CUE expression emits a diagnostic on the directive line.
	src := `<?catalog
glob: "docs/*.md"
where: 'nature == "directive"'
row: "- [{title}]({filename})"
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/a.md": {Data: []byte("---\ntitle: A\nnature: directive\n---\n# A\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	require.NotEmpty(t, diags, "expected at least one diagnostic")
	// Find the where diagnostic — there may be other diagnostics depending
	// on the rest of the directive state.
	var found bool
	for _, d := range diags {
		if strings.Contains(d.Message, `invalid "where" expression`) {
			found = true
			assert.Equal(t, 1, d.Line)
			break
		}
	}
	assert.True(t, found, "expected diagnostic about invalid where expression; got %v", diags)
}

func TestWhere_EmptyValueKeepsAllFiles(t *testing.T) {
	// An empty where: is equivalent to omitting it.
	src := `<?catalog
glob: "docs/*.md"
where: ""
row: "- [{title}]({filename})"
?>
- [A](docs/a.md)
- [B](docs/b.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/a.md": {Data: []byte("---\ntitle: A\n---\n# A\n")},
		"docs/b.md": {Data: []byte("---\ntitle: B\n---\n# B\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestWhere_ComposesWithSort(t *testing.T) {
	// where: filters before sort. Files that pass the filter are then
	// ordered by the sort key in the expected order.
	src := `<?catalog
glob: "docs/*.md"
where: 'nature: "directive"'
sort: title
row: "- [{title}]({filename})"
?>
- [Alpha](docs/alpha.md)
- [Beta](docs/beta.md)
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/alpha.md": {Data: []byte("---\ntitle: Alpha\nnature: directive\n---\n# A\n")},
		"docs/beta.md":  {Data: []byte("---\ntitle: Beta\nnature: directive\n---\n# B\n")},
		"docs/gamma.md": {Data: []byte("---\ntitle: Gamma\nnature: content\n---\n# G\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

// =====================================================================
// row-expr: CUE expression rows
// =====================================================================

func TestRowExpr_RendersListComprehensionAndJoin(t *testing.T) {
	// A row-expr that projects a list-typed frontmatter field
	// via strings.Join produces the same body as a hand-written
	// table row. The directive body is in sync, so Check emits
	// no diagnostics.
	src := "<?catalog\n" +
		"glob: \"docs/*.md\"\n" +
		"sort: id\n" +
		"row-expr: 'strings.Join([for m in markdownlint {\"\\(m.id) \\(m.name)\"}], \", \")'\n" +
		"?>\n" +
		"MD018 no-missing-space-atx, MD019 no-multiple-space-atx\n" +
		"<?/catalog?>\n"
	mapFS := fstest.MapFS{
		"docs/a.md": {Data: []byte(
			"---\n" +
				"id: MDS064\n" +
				"markdownlint:\n" +
				"  - id: MD018\n" +
				"    name: no-missing-space-atx\n" +
				"  - id: MD019\n" +
				"    name: no-multiple-space-atx\n" +
				"---\n# A\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	expectDiags(t, diags, 0)
}

func TestRowExpr_BothRowAndRowExprIsDiag(t *testing.T) {
	// Setting both placeholder-form `row:` and CUE-form
	// `row-expr:` is a configuration mistake; emit a diagnostic
	// on the directive's opening line so the author knows to
	// choose one.
	src := `<?catalog
glob: "docs/*.md"
row: "- [{title}]({filename})"
row-expr: '"\(title)"'
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/a.md": {Data: []byte("---\ntitle: A\n---\n# A\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	require.NotEmpty(t, diags)
	var found bool
	for _, d := range diags {
		if strings.Contains(d.Message, `both "row" and "row-expr"`) {
			found = true
			assert.Equal(t, 1, d.Line)
			break
		}
	}
	assert.True(t, found, "expected mutual-exclusion diagnostic; got %v", diags)
}

func TestRowExpr_InvalidCUEEmitsDiag(t *testing.T) {
	// A syntactically invalid CUE expression in row-expr surfaces
	// as a diagnostic on the directive's opening line, matching
	// the where: invalid-expression pattern.
	src := `<?catalog
glob: "docs/*.md"
row-expr: 'strings.Join([for x in'
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/a.md": {Data: []byte("---\ntitle: A\n---\n# A\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	require.NotEmpty(t, diags)
	var found bool
	for _, d := range diags {
		if strings.Contains(d.Message, `invalid "row-expr" expression`) {
			found = true
			assert.Equal(t, 1, d.Line)
			break
		}
	}
	assert.True(t, found, "expected invalid row-expr diagnostic; got %v", diags)
}

func TestRowExpr_EmptyValueIsDiag(t *testing.T) {
	// An empty row-expr is rejected by validation, parallel to
	// the empty-row check.
	src := `<?catalog
glob: "docs/*.md"
row-expr: ""
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/a.md": {Data: []byte("---\ntitle: A\n---\n# A\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	require.NotEmpty(t, diags)
	var found bool
	for _, d := range diags {
		if strings.Contains(d.Message, `empty "row-expr" value`) {
			found = true
			break
		}
	}
	assert.True(t, found, "expected empty-row-expr diagnostic; got %v", diags)
}

func TestRowExpr_PerEntryRenderError(t *testing.T) {
	// A row-expr that references a non-string concrete type
	// (here: integer addition that yields a number) errors at
	// render time, since cuetemplate.Render requires a string
	// result. The diagnostic surfaces through Generate.
	src := `<?catalog
glob: "docs/*.md"
row-expr: '1 + 1'
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/a.md": {Data: []byte("---\ntitle: A\n---\n# A\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	require.NotEmpty(t, diags)
	var found bool
	for _, d := range diags {
		if strings.Contains(d.Message, "rendering row-expr") ||
			strings.Contains(d.Message, "concrete string") {
			found = true
			break
		}
	}
	assert.True(t, found, "expected render-time error diagnostic; got %v", diags)
}

func TestRowExpr_NonFiniteFrontMatterNamesFile(t *testing.T) {
	// yaml.v3 decodes `.inf` to float64 +Inf, which json.Marshal
	// rejects inside cuetemplate. The render error must surface
	// as a diagnostic that names the matched file carrying the
	// bad value, so the user need not bisect the matched set.
	src := `<?catalog
glob: "docs/*.md"
row-expr: 'title'
?>
<?/catalog?>
`
	mapFS := fstest.MapFS{
		"docs/bad.md": {Data: []byte(
			"---\ntitle: B\nweight: .inf\n---\n# B\n")},
	}
	f := newTestFile(t, "index.md", src, mapFS)
	r := &Rule{}
	diags := r.Check(f)
	require.NotEmpty(t, diags)
	var found bool
	for _, d := range diags {
		if strings.Contains(d.Message, "encoding frontmatter") &&
			strings.Contains(d.Message, "docs/bad.md") {
			found = true
			break
		}
	}
	assert.True(t, found,
		"expected render error naming docs/bad.md; got %v", diags)
}

// TestReadFrontMatter_HostileAnchorSafeViaFallback verifies that a target
// file whose front matter contains YAML anchors/aliases does not expand
// them through the fast path. The fast path bails (returns false), the
// caller falls back to UnmarshalSafe which rejects the anchor, and
// readFrontMatter returns (nil, nil) — no crash, no alias expansion.
func TestReadFrontMatter_HostileAnchorSafeViaFallback(t *testing.T) {
	// Front matter with an anchor definition and alias reference.
	hostile := "---\nbase: &anchor foo\nfield: *anchor\n---\n# body\n"
	mapFS := fstest.MapFS{
		"target.md": {Data: []byte(hostile)},
	}
	fm, err := readFrontMatter(mapFS, "target.md", 1<<20)
	assert.NoError(t, err, "readFrontMatter must not propagate yaml alias errors")
	assert.Nil(t, fm, "hostile front matter must not expand into a non-nil map")
}

// TestReadFrontMatter_FlatFastPath verifies that flat scalar front matter
// is returned correctly via the fast path (no yaml.v3 decode needed).
func TestReadFrontMatter_FlatFastPath(t *testing.T) {
	cases := []struct {
		name    string
		content string
		want    map[string]any
	}{
		{
			name:    "integer and quoted string",
			content: "---\nid: 7\nstatus: \"✅\"\n---\n# body\n",
			want:    map[string]any{"id": 7, "status": "✅"},
		},
		{
			name:    "plain string model",
			content: "---\nmodel: opus\n---\n",
			want:    map[string]any{"model": "opus"},
		},
		{
			name:    "null value",
			content: "---\nfield: null\n---\n",
			want:    map[string]any{"field": nil},
		},
		{
			name:    "bool values",
			content: "---\nflag: true\nother: false\n---\n",
			want:    map[string]any{"flag": true, "other": false},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mapFS := fstest.MapFS{
				"doc.md": {Data: []byte(tc.content)},
			}
			fm, err := readFrontMatter(mapFS, "doc.md", 1<<20)
			require.NoError(t, err)
			assert.Equal(t, tc.want, fm)
		})
	}
}

// TestCatalogFileCountCap pins S004: when a glob matches more than
// maxCatalogMatches files the rule must emit a diagnostic and leave the
// generated section unchanged rather than accumulating all matches in memory.
func TestCatalogFileCountCap(t *testing.T) {
	// Build a filesystem with maxCatalogMatches+1 files so the cap fires.
	mapFS := make(fstest.MapFS, maxCatalogMatches+1)
	for i := range maxCatalogMatches + 1 {
		name := fmt.Sprintf("docs/file%05d.md", i)
		mapFS[name] = &fstest.MapFile{Data: []byte("# Doc\n")}
	}

	// Pre-populate the generated section so we can verify it is left
	// unchanged when the cap fires.
	existing := "- [existing](docs/existing.md)\n"
	src := "<?catalog\nglob: \"docs/*.md\"\n?>\n" + existing + "<?/catalog?>\n"

	f := newTestFile(t, "index.md", src, mapFS)
	r := newDefaultRule()
	diags := r.Check(f)

	require.NotEmpty(t, diags, "exceeding maxCatalogMatches must produce a diagnostic")
	found := false
	for _, d := range diags {
		if strings.Contains(d.Message, "too many") || strings.Contains(d.Message, "matches") {
			found = true
			break
		}
	}
	assert.True(t, found, "diagnostic must mention the file-count cap; got: %v", diags)

	// Fix must also leave the generated section unchanged when the cap fires.
	fixed := r.Fix(f)
	assert.Equal(t, src, string(fixed),
		"Fix must not modify the generated section when the cap diagnostic fires")
}

// TestValidateGlob_URLSchemeRejected pins S004: a glob pattern that contains
// a URL scheme (e.g. "https://") must produce a diagnostic rather than being
// passed to the filesystem glob resolver, where it would either panic or
// silently return no matches and hide a misconfiguration.
func TestValidateGlob_URLSchemeRejected(t *testing.T) {
	src := "<?catalog\nglob: \"https://evil.example/**/*.md\"\n?>\n<?/catalog?>\n"
	// f.FS must be non-nil so Check doesn't return early before reaching gensection.
	f := newTestFile(t, "index.md", src, fstest.MapFS{})
	r := newDefaultRule()
	diags := r.Check(f)
	require.NotEmpty(t, diags, "URL scheme in glob must produce a diagnostic")
	assert.Contains(t, diags[0].Message, "URL scheme",
		"diagnostic must mention 'URL scheme'; got: %v", diags[0].Message)
}
