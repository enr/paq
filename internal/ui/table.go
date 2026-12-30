package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"regexp"

	"github.com/charmbracelet/lipgloss"
	"github.com/enr/paq/internal/config"
	"github.com/enr/paq/internal/registry"
	"github.com/enr/paq/internal/state"
	"github.com/enr/paq/internal/template"
	"github.com/enr/paq/internal/version"
)

// unresolvedVersionPlaceholder matches {{version}} and its variants
// (version_major, version_minor, version_patch, version_build). Fields that
// still contain one of these after an offline-only resolution (no pinned
// version available) are shown raw rather than substituting an empty string.
var unresolvedVersionPlaceholder = regexp.MustCompile(`\{\{\s*version(_major|_minor|_patch|_build)?\s*\}\}`)

// extPlaceholder matches {{ext}}, the only dest placeholder whose value
// depends on the platform alone (no recipe overrides involved).
var extPlaceholder = regexp.MustCompile(`\{\{\s*ext\s*\}\}`)

var (
	headerStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("12"))
	nameStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("10"))
	dimStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	labelStyle  = lipgloss.NewStyle().Bold(true).Width(16)
)

// LsEntry is a row of `paq ls`: an installed record plus whether the paths it
// owns are still on disk. A distinct type from state.InstalledApp on purpose —
// the state file is serialized from that struct, and "missing" is a fact about
// the filesystem right now, not something to persist.
type LsEntry struct {
	state.InstalledApp
	// Missing reports that the record's files are gone: paq believes the tool
	// is installed and it is not.
	Missing bool `json:"missing"`
}

// PrintLsTable prints the table of installed packages.
func PrintLsTable(entries []LsEntry) error {
	if Global.JSON {
		return PrintJSON(entries)
	}

	packages := make([]state.InstalledApp, len(entries))
	for i, e := range entries {
		packages[i] = e.InstalledApp
	}
	pkgs := sortedPackages(packages)

	headers := []string{"NAME", "VERSION", "KIND"}
	rows := make([][]string, len(pkgs))
	for i, rec := range pkgs {
		rows[i] = []string{rec.Name, rec.Version, rec.Kind}
	}
	w := colWidths(headers, rows)

	if !IsColorEnabled() {
		// Output plain text
		fmtStr := fmt.Sprintf("%%-%ds %%-%ds %%-%ds %%s\n", w[0], w[1], w[2])
		fmt.Printf(fmtStr, headers[0], headers[1], headers[2], "DEST")
		fmt.Printf(fmtStr, strings.Repeat("-", w[0]), strings.Repeat("-", w[1]), strings.Repeat("-", w[2]), "----")
		for _, rec := range pkgs {
			fmt.Printf(fmtStr, rec.Name, rec.Version, rec.Kind, lsDest(rec))
		}
		return nil
	}

	header := fmt.Sprintf("%s  %s  %s  %s",
		headerStyle.Width(w[0]).Render(headers[0]),
		headerStyle.Width(w[1]).Render(headers[1]),
		headerStyle.Width(w[2]).Render(headers[2]),
		headerStyle.Render("DEST"),
	)
	fmt.Println(header)

	for _, rec := range pkgs {
		row := fmt.Sprintf("%s  %s  %s  %s",
			nameStyle.Width(w[0]).Render(rec.Name),
			lipgloss.NewStyle().Width(w[1]).Render(rec.Version),
			dimStyle.Width(w[2]).Render(rec.Kind),
			dimStyle.Render(lsDest(rec)),
		)
		fmt.Println(row)
	}
	return nil
}

// lsDest is the DEST cell of rec: where its executables are when they sit in a
// shared bin directory, e.g. "~/.local/bin/jq" or "~/.local/bin/{uv,uvx}".
func lsDest(rec state.InstalledApp) string {
	if rec.Kind != "binaries" || len(rec.Files) == 0 {
		return homeRelative(rec.Dest)
	}
	if len(rec.Files) == 1 {
		return homeRelative(rec.Files[0])
	}
	names := make([]string, len(rec.Files))
	for i, f := range rec.Files {
		names[i] = filepath.Base(f)
	}
	return homeRelative(rec.Dest) + string(filepath.Separator) + "{" + strings.Join(names, ",") + "}"
}

// homeRelative shortens a path under the home directory to ~/..., the way
// the manifest writes destinations. Only for human output: --json keeps
// absolute paths.
func homeRelative(path string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return path
	}
	rel, err := filepath.Rel(home, path)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return path
	}
	return "~" + string(filepath.Separator) + rel
}

// RegistryEntry is a row of the table of specs available in the registry.
type RegistryEntry struct {
	Name    string `json:"name"`
	Backend string `json:"backend"`
	Repo    string `json:"repo"`
	Source  string `json:"source"` // embedded, registry or user
	// Description and Homepage are empty for a recipe that sets none.
	Description string `json:"description,omitempty"`
	Homepage    string `json:"homepage,omitempty"`
}

// PrintAvailableTable prints the table of specs available in the embedded registry.
func PrintAvailableTable(entries []RegistryEntry) error {
	if Global.JSON {
		return PrintJSON(entries)
	}

	cell := func(s string) string {
		if s == "" {
			return "-"
		}
		return s
	}

	headers := []string{"NAME", "BACKEND", "SOURCE", "REPO"}
	rows := make([][]string, len(entries))
	for i, r := range entries {
		rows[i] = []string{r.Name, cell(r.Backend), cell(r.Source), cell(r.Repo)}
	}
	w := colWidths(headers, rows)

	if !IsColorEnabled() {
		fmtStr := fmt.Sprintf("%%-%ds %%-%ds %%-%ds %%-%ds %%s\n", w[0], w[1], w[2], w[3])
		fmt.Printf(fmtStr, headers[0], headers[1], headers[2], headers[3], "DESCRIPTION")
		fmt.Printf(fmtStr, strings.Repeat("-", w[0]), strings.Repeat("-", w[1]), strings.Repeat("-", w[2]), strings.Repeat("-", w[3]), "-----------")
		for _, r := range entries {
			fmt.Printf(fmtStr, r.Name, cell(r.Backend), cell(r.Source), cell(r.Repo), cell(r.Description))
		}
		return nil
	}

	header := fmt.Sprintf("%s  %s  %s  %s  %s",
		headerStyle.Width(w[0]).Render(headers[0]),
		headerStyle.Width(w[1]).Render(headers[1]),
		headerStyle.Width(w[2]).Render(headers[2]),
		headerStyle.Width(w[3]).Render(headers[3]),
		headerStyle.Render("DESCRIPTION"),
	)
	fmt.Println(header)

	for _, r := range entries {
		row := fmt.Sprintf("%s  %s  %s  %s  %s",
			nameStyle.Width(w[0]).Render(r.Name),
			dimStyle.Width(w[1]).Render(cell(r.Backend)),
			dimStyle.Width(w[2]).Render(cell(r.Source)),
			dimStyle.Width(w[3]).Render(cell(r.Repo)),
			cell(r.Description),
		)
		fmt.Println(row)
	}
	return nil
}

// OutdatedEntry is a row of the "paq outdated" table: an app pinned to
// "latest" whose installed version differs from the resolved upstream one,
// or that has a newer release held back by minimum_release_age.
type OutdatedEntry struct {
	Name      string `json:"name"`
	Installed string `json:"installed"`
	Latest    string `json:"latest"`
	// Outdated is false for a row listed only for its Pending release
	// (Latest is already installed).
	Outdated bool `json:"outdated"`
	// Pending is the newest release skipped for being younger than
	// minimum_release_age, nil if none.
	Pending *version.PendingRelease `json:"pending,omitempty"`
	// Error is set, and Installed and Latest empty, when the app could not be
	// checked. Such an entry is only listed in --json.
	Error string `json:"error,omitempty"`
	Hint  string `json:"hint,omitempty"`
}

// pendingText renders a release held back by minimum_release_age, e.g.
// "0.9.3 (18h old, eligible in 5h)".
func pendingText(p *version.PendingRelease) string {
	now := time.Now()
	return fmt.Sprintf("%s (%s old, eligible in %s)", p.Version, shortDuration(now.Sub(p.PublishedAt)), shortDuration(p.EligibleAt.Sub(now)))
}

// shortDuration renders d coarsely, in hours below two days, else in days.
func shortDuration(d time.Duration) string {
	switch {
	case d < time.Hour:
		return "<1h"
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

// PrintOutdatedTable prints the apps that have a newer upstream version available.
func PrintOutdatedTable(entries []OutdatedEntry) error {
	if Global.JSON {
		return PrintJSON(entries)
	}

	if len(entries) == 0 {
		Notice("All tools are up to date.")
		return nil
	}

	headers := []string{"APP", "INSTALLED"}
	rows := make([][]string, len(entries))
	for i, e := range entries {
		rows[i] = []string{e.Name, e.Installed}
	}
	w := colWidths(headers, rows)

	if !IsColorEnabled() {
		fmtStr := fmt.Sprintf("%%-%ds %%-%ds %%s\n", w[0], w[1])
		fmt.Printf(fmtStr, headers[0], headers[1], "LATEST")
		fmt.Printf(fmtStr, strings.Repeat("-", w[0]), strings.Repeat("-", w[1]), "------")
		for _, e := range entries {
			var latest []string
			if e.Outdated {
				latest = append(latest, e.Latest)
			}
			if e.Pending != nil {
				latest = append(latest, pendingText(e.Pending))
			}
			fmt.Printf(fmtStr, e.Name, e.Installed, strings.Join(latest, "  "))
		}
		return nil
	}

	header := fmt.Sprintf("%s  %s  %s",
		headerStyle.Width(w[0]).Render(headers[0]),
		headerStyle.Width(w[1]).Render(headers[1]),
		headerStyle.Render("LATEST"),
	)
	fmt.Println(header)

	latestStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("11")).Bold(true) // yellow: draws the eye to the new version
	for _, e := range entries {
		// Yellow only for what "paq upgrade" would install; a release held
		// back by minimum_release_age is dimmed.
		var latest []string
		if e.Outdated {
			latest = append(latest, latestStyle.Render(e.Latest))
		}
		if e.Pending != nil {
			latest = append(latest, dimStyle.Render(pendingText(e.Pending)))
		}
		row := fmt.Sprintf("%s  %s  %s",
			nameStyle.Width(w[0]).Render(e.Name),
			dimStyle.Width(w[1]).Render(e.Installed),
			strings.Join(latest, "  "),
		)
		fmt.Println(row)
	}
	return nil
}

// AuditEntry is a row of the "paq audit" table: an installed record and the
// known vulnerabilities affecting its version.
type AuditEntry struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	// Checked is false when the tool has no vulnerability source: Vulns is then
	// empty because nothing was looked up, not because nothing is known.
	Checked bool     `json:"checked"`
	Vulns   []string `json:"vulns"`
}

// maxAuditIDs caps the vulnerability IDs listed per row in the table; --json
// carries them all.
const maxAuditIDs = 3

// auditText renders the VULNS cell, e.g. "5  GHSA-a, GHSA-b, GHSA-c (+2 more)".
func auditText(e AuditEntry) string {
	switch {
	case !e.Checked:
		return "? (no vulnerability source)"
	case len(e.Vulns) == 0:
		return "none known"
	case len(e.Vulns) <= maxAuditIDs:
		return fmt.Sprintf("%d  %s", len(e.Vulns), strings.Join(e.Vulns, ", "))
	default:
		return fmt.Sprintf("%d  %s (+%d more)", len(e.Vulns), strings.Join(e.Vulns[:maxAuditIDs], ", "), len(e.Vulns)-maxAuditIDs)
	}
}

// PrintAuditTable prints the installed tools with their known vulnerabilities.
func PrintAuditTable(entries []AuditEntry) error {
	if Global.JSON {
		return PrintJSON(entries)
	}

	headers := []string{"APP", "VERSION"}
	rows := make([][]string, len(entries))
	for i, e := range entries {
		rows[i] = []string{e.Name, e.Version}
	}
	w := colWidths(headers, rows)

	if !IsColorEnabled() {
		fmtStr := fmt.Sprintf("%%-%ds %%-%ds %%s\n", w[0], w[1])
		fmt.Printf(fmtStr, headers[0], headers[1], "VULNS")
		fmt.Printf(fmtStr, strings.Repeat("-", w[0]), strings.Repeat("-", w[1]), "-----")
		for _, e := range entries {
			fmt.Printf(fmtStr, e.Name, e.Version, auditText(e))
		}
		return nil
	}

	fmt.Printf("%s  %s  %s\n",
		headerStyle.Width(w[0]).Render(headers[0]),
		headerStyle.Width(w[1]).Render(headers[1]),
		headerStyle.Render("VULNS"),
	)
	vulnStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("9")).Bold(true) // red: a known vulnerability
	for _, e := range entries {
		vulns := dimStyle.Render(auditText(e))
		if len(e.Vulns) > 0 {
			vulns = vulnStyle.Render(auditText(e))
		}
		fmt.Printf("%s  %s  %s\n",
			nameStyle.Width(w[0]).Render(e.Name),
			dimStyle.Width(w[1]).Render(e.Version),
			vulns,
		)
	}
	return nil
}

// PrintConfigShow prints the evaluated user configuration path and its data:
// the effective defaults (configured or built-in), the registry cache
// location and installed snapshot (if any), and the declared apps.
// pathSource is the flag or variable that chose path, or "default".
// ext is the platform's executable extension, substituted for {{ext}} in the
// apps' dest column.
func PrintConfigShow(path, pathSource string, exists bool, defaults config.Defaults, effBin, effOpt, ext string, apps map[string]config.AppEntry, registryCfg config.RegistrySettings, registryDir string, registryMeta *registry.Meta, registryOpenErr error) error {
	if Global.JSON {
		cache := map[string]any{"dir": registryDir}
		switch {
		case registryOpenErr != nil:
			cache["error"] = registryOpenErr.Error()
		case registryMeta != nil:
			cache["installed"] = true
			cache["version"] = registryMeta.Version
			cache["fetched_at"] = registryMeta.FetchedAt
		default:
			cache["installed"] = false
		}
		out := map[string]any{
			"path":               path,
			"path_source":        pathSource,
			"exists":             exists,
			"defaults":           map[string]string{"bin": defaults.Bin, "opt": defaults.Opt},
			"effective_defaults": map[string]string{"bin": effBin, "opt": effOpt},
			"registry":           map[string]string{"url": registryCfg.URL, "public_key": registryCfg.PublicKey},
			"registry_cache":     cache,
			"apps":               apps,
		}
		return PrintJSON(out)
	}

	// Key in bold blue, value in green, annotations in gray, so labels and
	// values are distinguishable at a glance.
	keyStyle := labelStyle.Foreground(lipgloss.Color("12"))
	val := func(s string) string {
		if IsColorEnabled() {
			return nameStyle.Render(s)
		}
		return s
	}
	dim := func(s string) string {
		if IsColorEnabled() {
			return dimStyle.Render(s)
		}
		return s
	}
	render := func(label, value string) {
		if IsColorEnabled() {
			fmt.Fprintf(os.Stdout, "%s %s\n", keyStyle.Render(label+":"), value)
		} else {
			fmt.Printf("%-16s %s\n", label+":", value)
		}
	}
	section := func(title string) {
		if IsColorEnabled() {
			fmt.Println(headerStyle.Render(title))
		} else {
			fmt.Println(title)
		}
	}
	source := func(configured string) string {
		if configured != "" {
			return "(from [defaults])"
		}
		return "(built-in)"
	}

	fmt.Println()
	origin := "(from " + pathSource + ")"
	if pathSource == "default" {
		origin = "(default location)"
	}
	if !exists {
		origin += " (not found — using built-in defaults)"
	}
	render("Config", val(path)+"  "+dim(origin))

	fmt.Println()
	section("Defaults")
	render("bin", fmt.Sprintf("%s  %s", val(effBin), dim(source(defaults.Bin))))
	render("opt", fmt.Sprintf("%s  %s", val(effOpt), dim(source(defaults.Opt))))

	fmt.Println()
	section("Registry")
	if registryCfg.URL != "" || registryCfg.PublicKey != "" {
		render("url", val(registryCfg.URL))
		render("public_key", val(registryCfg.PublicKey))
	}
	switch {
	case registryOpenErr != nil:
		render("cache", val(registryDir)+" "+dim("(unusable: "+registryOpenErr.Error()+")"))
	case registryMeta != nil:
		render("cache", val(registryDir))
		render("installed", fmt.Sprintf("%s  %s", val(registryMeta.Version), dim(registryMeta.FetchedAt.Local().Format("2006-01-02 15:04"))))
	default:
		render("cache", val(registryDir)+" "+dim("(not installed — run `paq registry update`)"))
	}

	fmt.Println()
	if len(apps) == 0 {
		section("Apps")
		fmt.Println(dim("(none configured)"))
		return nil
	}
	section(fmt.Sprintf("Apps (%d)", len(apps)))

	keys := make([]string, 0, len(apps))
	for k := range apps {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	type appRow struct{ use, ver, dest string }
	rowData := make(map[string]appRow, len(keys))
	tableRows := make([][]string, len(keys))
	for i, k := range keys {
		a := apps[k]
		use := a.Use
		if use == "" {
			use = k
		}
		ver := a.Version
		if ver == "" {
			ver = "(default)"
		}
		dest := extPlaceholder.ReplaceAllLiteralString(a.Dest, ext)
		if dest == "" {
			dest = "(default)"
		}
		rowData[k] = appRow{use, ver, dest}
		tableRows[i] = []string{k, use, ver}
	}

	headers := []string{"APP", "USE", "VERSION"}
	w := colWidths(headers, tableRows)

	if IsColorEnabled() {
		header := fmt.Sprintf("%s  %s  %s  %s",
			headerStyle.Width(w[0]).Render(headers[0]),
			headerStyle.Width(w[1]).Render(headers[1]),
			headerStyle.Width(w[2]).Render(headers[2]),
			headerStyle.Render("DEST"),
		)
		fmt.Println(header)
	} else {
		fmtStr := fmt.Sprintf("%%-%ds %%-%ds %%-%ds %%s\n", w[0], w[1], w[2])
		fmt.Printf(fmtStr, headers[0], headers[1], headers[2], "DEST")
	}
	for _, k := range keys {
		row := rowData[k]
		if IsColorEnabled() {
			fmt.Printf("%s  %s  %s  %s\n",
				nameStyle.Width(w[0]).Render(k),
				dimStyle.Width(w[1]).Render(row.use),
				lipgloss.NewStyle().Width(w[2]).Render(row.ver),
				dimStyle.Render(row.dest),
			)
		} else {
			fmtStr := fmt.Sprintf("%%-%ds %%-%ds %%-%ds %%s\n", w[0], w[1], w[2])
			fmt.Printf(fmtStr, k, row.use, row.ver, row.dest)
		}
	}
	return nil
}

// PrintInfoDetail prints a tool's details (recipe + installed versions).
// inManifest tells an app the manifest declares from a registry tool, whose app
// only names the recipe.
// installed contains all the app's versions present in the state (can be
// empty). lockedVersion is the version pinned for name in paq.lock.toml, or
// "" if the app is unpinned or doesn't track "latest". vars carries the
// offline-resolved template placeholders (platform, arch/os/env overrides,
// meta-templates, and the version when pinned); fields that still contain an
// unresolved {{version}}-family placeholder are shown raw instead of resolved.
func PrintInfoDetail(name string, spec config.Spec, app config.AppEntry, inManifest bool, installed []state.InstalledApp, lockedVersion string, vars template.Vars) error {
	if Global.JSON {
		out := map[string]any{
			"name":        name,
			"spec":        spec,
			"app":         app,
			"in_manifest": inManifest,
			"installed":   installed,
		}
		if lockedVersion != "" {
			out["locked_version"] = lockedVersion
		}
		return PrintJSON(out)
	}

	render := func(label, value string) {
		if value == "" {
			return
		}
		if IsColorEnabled() {
			fmt.Fprintf(os.Stdout, "%s %s\n", labelStyle.Render(label+":"), value)
		} else {
			fmt.Printf("%-16s %s\n", label+":", value)
		}
	}

	fmt.Println()
	if inManifest {
		render("App", name)
	} else {
		render("App", name+" (not in the manifest)")
	}
	render("Version", app.Version)
	if lockedVersion != "" {
		render("Locked ver", lockedVersion+" (paq.lock.toml)")
	}
	render("Dest", app.Dest)
	fmt.Println()
	render("Spec", app.Use)
	render("Description", spec.Description)
	render("Homepage", spec.Homepage)
	render("Origin", spec.Origin)
	render("Backend", spec.Backend)
	render("Repo", spec.Repo)
	render("Package", spec.Package)
	render("Depends", strings.Join(spec.Depends, ", "))
	render("Default version", spec.DefaultVersion)
	render("Source", spec.Source)
	resolvedAsset := resolveOrRaw(spec.Asset, vars)
	render("Asset", resolvedAsset)
	// Make the resolved asset name available as {{asset}}, mirroring the
	// install pipeline, so sha256_asset (e.g. "{{asset}}.sha256sum") resolves too.
	if resolvedAsset != "" {
		if vars.Extra == nil {
			vars.Extra = make(map[string]string)
		}
		vars.Extra["asset"] = resolvedAsset
	}
	render("Archive", resolveOrRaw(spec.Archive, vars))
	render("Extract", resolveOrRaw(spec.Extract, vars))
	render("Binaries", strings.Join(formatBinaries(spec.Binaries), ", "))
	if spec.StripComponents > 0 {
		render("Strip", fmt.Sprintf("%d", spec.StripComponents))
	}
	render("Subdir", spec.Subdir)
	render("Path dir", spec.PathDir)
	render("SHA256", spec.Verify.SHA256)
	render("SHA256Asset", resolveOrRaw(spec.Verify.SHA256Asset, vars))

	if len(installed) == 0 {
		fmt.Println()
		fmt.Println("(not installed)")
		return nil
	}

	for _, rec := range sortedPackages(installed) {
		fmt.Println()
		render("Installed ver", rec.Version)
		render("Installed at", rec.InstalledAt.Format("2006-01-02 15:04:05"))
		render("Kind", rec.Kind)
		render("Dest", rec.Dest)
		render("Source URL", rec.Source)
		render("SHA256", rec.SHA256)
	}
	return nil
}

// resolveOrRaw resolves raw's {{placeholder}}s against vars, falling back to
// raw unchanged if it still contains an unpinned {{version}}-family
// placeholder or if resolution fails (e.g. an unknown placeholder).
func resolveOrRaw(raw string, vars template.Vars) string {
	if raw == "" {
		return ""
	}
	if vars.Version == "" && unresolvedVersionPlaceholder.MatchString(raw) {
		return raw
	}
	resolved, err := template.Resolve(raw, vars)
	if err != nil {
		return raw
	}
	return resolved
}

// PrintSpecDetail prints the details of a single registry spec.
func PrintSpecDetail(name string, spec config.Spec) error {
	if Global.JSON {
		out := map[string]any{
			"name": name,
			"spec": spec,
		}
		return PrintJSON(out)
	}

	render := func(label, value string) {
		if value == "" {
			return
		}
		// An empty label (continuation row) is aligned without the colon.
		text := label
		if label != "" {
			text = label + ":"
		}
		if IsColorEnabled() {
			fmt.Fprintf(os.Stdout, "%s %s\n", labelStyle.Render(text), value)
		} else {
			fmt.Printf("%-16s %s\n", text, value)
		}
	}

	renderMap := func(label string, m map[string]string) {
		if len(m) == 0 {
			return
		}
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		first := true
		for _, k := range keys {
			if first {
				render(label, fmt.Sprintf("%s = %s", k, m[k]))
				first = false
			} else {
				render("", fmt.Sprintf("%s = %s", k, m[k]))
			}
		}
	}

	fmt.Println()
	render("Spec", name)
	render("Description", spec.Description)
	render("Homepage", spec.Homepage)
	render("Origin", spec.Origin)
	render("Backend", spec.Backend)
	render("Repo", spec.Repo)
	render("Package", spec.Package)
	render("Depends", strings.Join(spec.Depends, ", "))
	render("Default version", spec.DefaultVersion)
	render("Source", spec.Source)
	render("Asset", spec.Asset)
	render("Archive", spec.Archive)
	render("Extract", spec.Extract)
	for i, b := range formatBinaries(spec.Binaries) {
		if i == 0 {
			render("Binaries", b)
		} else {
			render("", b)
		}
	}
	if spec.StripComponents > 0 {
		render("Strip", fmt.Sprintf("%d", spec.StripComponents))
	}
	render("Subdir", spec.Subdir)
	render("Path dir", spec.PathDir)
	render("Chmod", spec.Chmod)
	renderMap("OS", spec.OS)
	renderMap("Arch", spec.Arch)
	renderMap("Env", spec.Env)
	if len(spec.Platforms) > 0 {
		render("Platforms", strings.Join(spec.Platforms, ", "))
	}
	render("SHA256", spec.Verify.SHA256)
	render("SHA256Asset", spec.Verify.SHA256Asset)
	render("Minisign key", spec.Verify.Minisign.PublicKey)
	render("Minisign sig", spec.Verify.Minisign.SignedAsset)
	render("Cosign key", pemBody(spec.Verify.Cosign.PublicKey))
	render("Cosign sig", spec.Verify.Cosign.Signature)
	render("Cosign bundle", spec.Verify.Cosign.Bundle)
	render("Cosign identity", spec.Verify.Cosign.CertificateIdentity)
	render("Cosign id regexp", spec.Verify.Cosign.CertificateIdentityRegexp)
	render("Cosign issuer", spec.Verify.Cosign.CertificateOIDCIssuer)
	if att := spec.Verify.GitHubAttestation; att != nil {
		repo := att.Repo
		if repo == "" {
			repo = spec.Repo
		}
		render("Attest repo", repo)
		render("Signer workflow", att.SignerWorkflow)
	}
	return nil
}

// pemBody returns the base64 body of a PEM block on a single line (without
// the BEGIN/END lines), so a multi-line key fits in one table row.
func pemBody(s string) string {
	var body []string
	for _, line := range strings.Split(strings.TrimSpace(s), "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "-----") {
			body = append(body, line)
		}
	}
	return strings.Join(body, "")
}

// formatBinaries renders each Binary as "from → to" (or just "from"/"to" when
// one of the two is missing, e.g. a bare download). Returns nil if the list is empty.
func formatBinaries(bins []config.Binary) []string {
	if len(bins) == 0 {
		return nil
	}
	out := make([]string, 0, len(bins))
	for _, b := range bins {
		switch {
		case b.From != "" && b.To != "":
			out = append(out, b.From+" → "+b.To)
		case b.From != "":
			out = append(out, b.From)
		default:
			out = append(out, b.To)
		}
	}
	return out
}

// colWidths computes, for each column, the width needed to fit both its
// header and every row's cell: max(len(header), max(len(cell))). Used so
// table columns don't truncate or misalign on long values.
func colWidths(headers []string, rows [][]string) []int {
	widths := make([]int, len(headers))
	for i, h := range headers {
		widths[i] = len(h)
	}
	for _, row := range rows {
		for i, cell := range row {
			if i < len(widths) && len(cell) > widths[i] {
				widths[i] = len(cell)
			}
		}
	}
	return widths
}

// sortedPackages returns a copy sorted by name then version.
func sortedPackages(in []state.InstalledApp) []state.InstalledApp {
	out := make([]state.InstalledApp, len(in))
	copy(out, in)
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Version < out[j].Version
	})
	return out
}
