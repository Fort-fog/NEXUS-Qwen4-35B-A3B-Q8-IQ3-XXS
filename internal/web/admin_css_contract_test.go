package web

import (
	"embed"
	"fmt"
	"io/fs"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// ===========================================================================
// Console markup / stylesheet contract.
//
// The admin console is rendered from templates/admin/*.html against exactly
// three stylesheets: base.css (tokens and reset), components.css (buttons,
// inputs, alerts, toasts) and admin.css (the console itself). Nothing else is
// linked, so a class that only exists in layout.css or pages.css is unstyled
// inside the console.
//
// That drift happened once already: the console templates emitted
// .console__grid/.nav-item/.content while admin.css styled a different
// vocabulary (.console__body/.sidebar__link/.console__content), which left the
// whole panel looking broken even though every automated check was green.
//
// This test is the guard rail. It parses the shell templates and fails when a
// class they emit has no rule in any of the three linked sheets, so the markup
// and the stylesheet cannot quietly diverge again.
// ===========================================================================

// shellTemplates are the two console documents that exist outside of any page
// body: the application frame and the sign-in screen.
var shellTemplates = []string{
	"templates/admin/layout.html",
	"templates/admin/login.html",
}

// adminTemplates are every console template. The shell pair is what the drift
// that broke the panel started from, but the same vocabulary gap silently
// removed the styles for the whole page body: admin.css styled .table while
// the pages emit .data-table, and .grid--kpis while they emit .kpis. That left
// every console table unstyled and wide enough to overflow a phone, so the
// contract is checked across the entire console, not just the shell.
var adminTemplates = []string{
	"templates/admin/account.html",
	"templates/admin/categories.html",
	"templates/admin/customer.html",
	"templates/admin/customer_form.html",
	"templates/admin/customers.html",
	"templates/admin/dashboard.html",
	"templates/admin/inventory.html",
	"templates/admin/layout.html",
	"templates/admin/login.html",
	"templates/admin/order.html",
	"templates/admin/orders.html",
	"templates/admin/partials.html",
	"templates/admin/product_form.html",
	"templates/admin/products.html",
	"templates/admin/settings.html",
}

// consoleSheets are the stylesheets the shell templates link, in load order.
var consoleSheets = []string{
	"static/css/base.css",
	"static/css/components.css",
	"static/css/admin.css",
}

// shellClassExceptions lists the class names that are legitimately present in
// the markup without a rule of their own. Every entry must say why, and the
// test fails on an entry that is no longer used so the list cannot rot.
var shellClassExceptions = map[string]string{
	// The template renders flash--{{.Notice.Kind}}; the prefix itself is never
	// a class in the DOM. The three resolved names all have rules in admin.css.
	"flash--": "template-composed modifier prefix, resolves to flash--error/--success/--info",

	// dashboard.html renders class="kpi kpi--{{.Tone}}" with the tone supplied
	// by lowTone()/the revenue tile. The bare prefix is not a DOM class; the
	// resolved names are styled in admin.css.
	"kpi--": "template-composed tone prefix, resolves to kpi--neutral/--success/--warning/--danger",
}

// cssHelperWords are Go template function names that can appear inside a class
// attribute's quoted value and survive the action scrubbing below. The class
// scanner stops a value at the first double quote, so an action such as
// class="input{{if index .Errors "name"}} is-invalid{{end}}" leaves the bare
// word "index" behind. It is a template builtin, never a class.
var cssHelperWords = map[string]bool{
	"index": true,
}

var (
	classAttrRE     = regexp.MustCompile(`(?s)class\s*=\s*"([^"]*)"`)
	templateAction  = regexp.MustCompile(`\{\{.*?\}\}`)
	singleClassName = regexp.MustCompile(`^[A-Za-z_-][A-Za-z0-9_-]*$`)
	cssClassToken   = regexp.MustCompile(`\.(-?[A-Za-z_][A-Za-z0-9_-]*)`)
	stylesheetLink  = regexp.MustCompile(`(?s)<link[^>]*rel="stylesheet"[^>]*href="([^"?]+)`)
)

// readAsset reads a file out of the embedded filesystems, the same way the
// running server does.
func readAsset(t *testing.T, fsys embed.FS, name string) string {
	t.Helper()
	raw, err := fs.ReadFile(fsys, name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(raw)
}

// templateClassUsage returns every static class name the template emits,
// mapped to the templates that use it. Template actions inside a class
// attribute are replaced with whitespace, so
// class="nav-item{{if eq .Key $.Active}} is-active{{end}}" contributes both
// "nav-item" and "is-active" and the action fragments contribute nothing.
func templateClassUsage(t *testing.T, fsys embed.FS, names []string) map[string][]string {
	t.Helper()
	used := map[string][]string{}
	for _, name := range names {
		src := readAsset(t, fsys, name)
		for _, match := range classAttrRE.FindAllStringSubmatch(src, -1) {
			value := templateAction.ReplaceAllString(match[1], " ")
			for _, class := range strings.Fields(value) {
				if !singleClassName.MatchString(class) {
					continue
				}
				if cssHelperWords[class] {
					continue
				}
				used[class] = append(used[class], name)
			}
		}
	}
	for class := range used {
		sort.Strings(used[class])
	}
	return used
}

// stylesheetClasses returns every class name a selector in the stylesheet
// mentions. Only selector preludes are scanned: declaration bodies are skipped,
// so data URIs and url() values never contribute a phantom class.
func stylesheetClasses(t *testing.T, fsys embed.FS, names []string) map[string]bool {
	t.Helper()
	defined := map[string]bool{}
	for _, name := range names {
		src := readAsset(t, fsys, name)
		for _, prelude := range cssPreludes(src) {
			if strings.HasPrefix(strings.TrimSpace(prelude), "@") {
				continue // @media / @supports prelude, no selectors in it
			}
			for _, m := range cssClassToken.FindAllStringSubmatch(prelude, -1) {
				defined[m[1]] = true
			}
		}
	}
	return defined
}

// cssPreludes splits a stylesheet into the text that precedes every "{" at any
// nesting depth, discarding comments and declaration bodies.
func cssPreludes(src string) []string {
	var (
		out   []string
		sel   strings.Builder
		depth int
	)
	for i := 0; i < len(src); {
		switch {
		case src[i] == '/' && i+1 < len(src) && src[i+1] == '*':
			end := strings.Index(src[i+2:], "*/")
			if end < 0 {
				return out
			}
			i += end + 2
		case src[i] == '{':
			out = append(out, sel.String())
			sel.Reset()
			depth++
			i++
		case src[i] == '}':
			sel.Reset()
			if depth > 0 {
				depth--
			}
			i++
		case src[i] == ';' && depth > 0:
			sel.Reset() // end of a declaration inside a block
			i++
		default:
			sel.WriteByte(src[i])
			i++
		}
	}
	return out
}

// TestAdminShellMarkupIsFullyStyled is the regression guard for the broken
// console: every class the shell templates emit must have a rule.
func TestAdminShellMarkupIsFullyStyled(t *testing.T) {
	used := templateClassUsage(t, adminTemplateFS, adminTemplates)
	defined := stylesheetClasses(t, staticFS, consoleSheets)

	// Parser self-check: a broken extractor would silently pass everything.
	if len(used) < 150 {
		t.Fatalf("template scanner found only %d classes, expected at least 150 across the console", len(used))
	}
	if len(defined) < 200 {
		t.Fatalf("stylesheet scanner found only %d classes, expected at least 200", len(defined))
	}
	for _, probe := range []string{"console__grid", "nav-item", "auth__split", "btn--primary", "sr-only"} {
		if !defined[probe] {
			t.Fatalf("stylesheet scanner missed the known class %q; the extractor is broken", probe)
		}
	}

	var missing []string
	for class, files := range used {
		if defined[class] {
			continue
		}
		if _, ok := shellClassExceptions[class]; ok {
			continue
		}
		missing = append(missing, fmt.Sprintf("%s (used in %s)", class, strings.Join(unique(files), ", ")))
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("%d class name(s) in the console shell have no rule in base.css, components.css or admin.css:\n  %s\n"+
			"Add the rule to admin.css (reusing the existing tokens) or, if the name is only a template\n"+
			"composition prefix, document it in shellClassExceptions.", len(missing), strings.Join(missing, "\n  "))
	}

	var stale []string
	for class := range shellClassExceptions {
		if _, ok := used[class]; !ok {
			stale = append(stale, class)
		}
	}
	sort.Strings(stale)
	if len(stale) > 0 {
		t.Errorf("shellClassExceptions lists %s, which the shell templates no longer emit; remove the entry",
			strings.Join(stale, ", "))
	}
}

// TestAdminTemplatesAreAllCovered makes sure the list above really is the
// console: a page template added under templates/admin and forgotten here
// would be unguarded.
func TestAdminTemplatesAreAllCovered(t *testing.T) {
	entries, err := fs.ReadDir(adminTemplateFS, "templates/admin")
	if err != nil {
		t.Fatalf("read templates/admin: %v", err)
	}
	known := map[string]bool{}
	for _, name := range adminTemplates {
		known[name] = true
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".html") {
			continue
		}
		full := "templates/admin/" + e.Name()
		if !known[full] {
			t.Errorf("%s is rendered into the console but is absent from adminTemplates; add it so its markup stays covered", full)
		}
	}
}

// TestAdminShellLinksExactlyTheAnalysedStylesheets keeps the contract honest:
// the test above only knows about the sheets the templates actually load.
func TestAdminShellLinksExactlyTheAnalysedStylesheets(t *testing.T) {
	want := map[string]bool{
		"/static/css/base.css":       true,
		"/static/css/components.css": true,
		"/static/css/admin.css":      true,
	}
	for _, name := range shellTemplates {
		src := readAsset(t, adminTemplateFS, name)
		links := stylesheetLink.FindAllStringSubmatch(src, -1)
		if len(links) != len(want) {
			t.Errorf("%s links %d stylesheets, want %d", name, len(links), len(want))
			continue
		}
		seen := map[string]bool{}
		for _, l := range links {
			href := l[1]
			if !strings.HasPrefix(href, "/static/") {
				href = "/static/" + strings.TrimPrefix(href, "static/")
			}
			if !want[href] {
				t.Errorf("%s links %s, which is not part of the console contract", name, href)
			}
			seen[href] = true
		}
		for href := range want {
			if !seen[href] {
				t.Errorf("%s no longer links %s", name, href)
			}
		}
	}
}

func unique(in []string) []string {
	out := in[:0:0]
	seen := map[string]bool{}
	for _, v := range in {
		if seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}
