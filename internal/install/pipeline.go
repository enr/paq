package install

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/enr/paq/internal/archive"
	"github.com/enr/paq/internal/backend"
	"github.com/enr/paq/internal/config"
	"github.com/enr/paq/internal/download"
	"github.com/enr/paq/internal/platform"
	"github.com/enr/paq/internal/state"
	"github.com/enr/paq/internal/template"
	"github.com/enr/paq/internal/verify"
	"github.com/enr/paq/internal/version"
)

// Hooks lets the pipeline emit UI events without importing the ui package.
type Hooks struct {
	OnStep  func(msg string)
	OnOK    func(msg string)
	OnFail  func(err error)
	OnInfo  func(msg string)
	OnWarn  func(msg string)
	OnDebug func(msg string)
	// OnResult is called once when the install succeeds, with what ended up
	// on disk (for machine-readable output).
	OnResult func(Result)
	// Force bypasses the already-installed check and reinstalls unconditionally.
	Force bool
	// RequireVerify fails the install of a recipe that configures no
	// verification instead of only warning (--require-verify or
	// PAQ_REQUIRE_VERIFY).
	RequireVerify bool
	// DryRun stops the pipeline once it knows what it would download and
	// where it would install it: OnResult gets a Result with Plan set, and
	// nothing is downloaded or written.
	DryRun bool
	// IgnoreLock skips paq.lock.toml when resolving a "latest"-tracking app,
	// forcing a live resolution even if a lock entry exists. Set by `paq
	// upgrade`, whose entire job is checking upstream for a newer release.
	IgnoreLock bool
	// HTTPClient overrides the client used for the GitHub backend and all
	// downloads (tests inject one pointed at an httptest server); nil uses
	// download.NewClient().
	HTTPClient *http.Client
	// CosignMissing is called when a keyless cosign signature must be verified
	// and no cosign is available. It returns true after installing cosign as a
	// regular tool, false to use paq's private copy, or an error to abort.
	// Nil means the private copy, without asking.
	CosignMissing func(ctx context.Context) (userInstalled bool, err error)
}

// Result describes a successful install.
type Result struct {
	Version string
	Dest    string
	// AlreadyInstalled is true when the version was already on disk and
	// nothing was downloaded.
	AlreadyInstalled bool
	// Plan is set only by a dry run that would install something.
	Plan *Plan
}

// Plan is what a dry run found it would do.
type Plan struct {
	URL string
	// Checks names the verifications the download would go through.
	Checks []string
	// Paths are the files (or the directory) the install would write, Links
	// the symlinks it would create in the bin directory.
	Paths, Links []string
}

// shownError marks an error as already shown to the user via the OnFail hook,
// so callers don't reprint it a second time.
type shownError struct{ err error }

func (e shownError) Error() string { return e.err.Error() }
func (e shownError) Unwrap() error { return e.err }

// ErrAlreadyShown reports whether err (or an error it wraps) has already been
// shown to the user by the pipeline.
func ErrAlreadyShown(err error) bool {
	var se shownError
	return errors.As(err, &se)
}

// lockedEntryFor returns the entry paq.lock.toml pins for appName, if the
// lockfile has one. Only consulted for an app that tracks "latest"
// (config.AppEntry.TracksLatest): a fixed version or a curated
// default_version is already deterministic and never needs one.
func lockedEntryFor(cfg *config.Config, appName string) (config.LockEntry, bool) {
	if cfg.Lock == nil {
		return config.LockEntry{}, false
	}
	entry, ok := cfg.Lock.Apps[appName]
	if !ok || entry.Version == "" {
		return config.LockEntry{}, false
	}
	return entry, true
}

// Run executes the complete pipeline to install a single app.
// On error, the outcome is shown only once via the OnFail hook, and the
// returned error is marked as already shown (shownError).
func Run(ctx context.Context, cfg *config.Config, appName string, progress download.ProgressFn, hooks *Hooks) (retErr error) {
	if hooks == nil {
		hooks = &Hooks{}
	}
	// Single point of error presentation: any error return is shown here
	// in red and marked as "already shown".
	defer func() {
		if retErr != nil && hooks.OnFail != nil {
			hooks.OnFail(retErr)
			retErr = shownError{err: retErr}
		}
	}()
	step := func(msg string) {
		if hooks.OnStep != nil {
			hooks.OnStep(msg)
		}
	}
	ok := func(msg string) {
		if hooks.OnOK != nil {
			hooks.OnOK(msg)
		}
	}
	// info reports the intermediate steps, shown with --verbose only.
	info := func(msg string) {
		if hooks.OnInfo != nil {
			hooks.OnInfo(msg)
		}
	}
	warn := func(msg string) {
		if hooks.OnWarn != nil {
			hooks.OnWarn(msg)
		}
	}
	dbg := func(format string, a ...any) {
		if hooks.OnDebug != nil {
			hooks.OnDebug(fmt.Sprintf(format, a...))
		}
	}

	// 1. Find the app and recipe in the config.
	app, found := cfg.Apps[appName]
	if !found {
		return fmt.Errorf("app %q not found in manifest", appName)
	}

	specName := app.Use
	if specName == "" {
		specName = appName
	}
	spec, found := cfg.Specs[specName]
	if !found {
		return fmt.Errorf("spec %q not found in registry", specName)
	}
	if spec.IsMeta() {
		return fmt.Errorf("%s uses meta-package %q, which installs nothing itself: install it by name (paq install %s)", appName, specName, specName)
	}
	dbg("app=%q spec=%q backend=%q version=%q dest=%q", appName, specName, spec.Backend, app.Version, app.Dest)

	// Reject a broken minisign configuration before any network access.
	// Minisign signs the sha256 checksum file: without sha256_asset there is
	// nothing to verify the signature against, and a half-configured minisign
	// would otherwise be silently skipped while looking enabled.
	if (spec.Verify.Minisign.PublicKey != "") != (spec.Verify.Minisign.SignedAsset != "") {
		return fmt.Errorf("spec %q: verify.minisign requires both public_key and signed_asset", specName)
	}
	if spec.Verify.Minisign.PublicKey != "" && spec.Verify.SHA256Asset == "" && spec.Verify.SHA256URL == "" {
		return fmt.Errorf("spec %q: verify.minisign requires sha256_asset or sha256_url (the signature is verified against the checksum file)", specName)
	}
	// The cosign signature covers the checksum document when one is
	// configured, otherwise the artifact itself.
	if err := validateCosign(spec.Verify.Cosign); err != nil {
		return fmt.Errorf("spec %q: %w", specName, err)
	}
	// A GitHub attestation is verified against the repository that must have
	// built the artifact: the recipe's, unless the block names another.
	var attestation verify.AttestationPolicy
	if att := spec.Verify.GitHubAttestation; att != nil {
		attestation = verify.AttestationPolicy{Repo: att.Repo, SignerWorkflow: att.SignerWorkflow}
		if attestation.Repo == "" {
			attestation.Repo = spec.Repo
		}
		if owner, name, found := strings.Cut(attestation.Repo, "/"); !found || owner == "" || name == "" || strings.Contains(name, "/") {
			return fmt.Errorf("spec %q: verify.github_attestation requires repo as \"owner/name\" (or a spec repo), got %q", specName, attestation.Repo)
		}
	}
	// Keyless signatures and attestations are checked by the cosign binary.
	needsCosign := spec.Verify.Cosign.Keyless() || spec.Verify.GitHubAttestation != nil
	// cosign cannot be the tool that verifies its own install.
	if specName == "cosign" && needsCosign {
		return fmt.Errorf("spec %q: cosign cannot be verified with a keyless signature or an attestation (it would need itself)", specName)
	}
	// The checksum document has exactly one source: a sibling of the asset
	// (sha256_asset) or an absolute URL (sha256_url). sha256_json only says how
	// to read that document, so it needs one of the two to point at.
	if spec.Verify.SHA256Asset != "" && spec.Verify.SHA256URL != "" {
		return fmt.Errorf("spec %q: verify.sha256_asset and verify.sha256_url are mutually exclusive", specName)
	}
	if spec.Verify.SHA256JSON != "" && spec.Verify.SHA256Asset == "" && spec.Verify.SHA256URL == "" {
		return fmt.Errorf("spec %q: verify.sha256_json requires sha256_asset or sha256_url (the document to read the hash from)", specName)
	}

	externalDirs, err := resolveExternalDirs(spec.ExternalDirs)
	if err != nil {
		return fmt.Errorf("spec %q: %w", specName, err)
	}
	if err := checkLinks(spec); err != nil {
		return fmt.Errorf("spec %q: %w", specName, err)
	}

	// Reject unsupported platforms immediately, before any network access.
	// The check uses the raw canonical values (plat.OS/plat.Arch), not the
	// tool's post-mapping ones.
	plat := platform.Detect()
	dbg("platform: os=%q arch=%q vendor=%q env=%q ext=%q", plat.OS, plat.Arch, plat.Vendor, plat.Env, plat.Ext)
	if !spec.SupportsPlatform(plat.OS, plat.Arch) {
		return fmt.Errorf("%q is not available for %s/%s (supported: %s)", specName, plat.OS, plat.Arch, strings.Join(spec.Platforms, ", "))
	}
	// Checked on the platform-overridden spec: an [x.<os>] block can set
	// 'extract' on a spec whose base declares 'binaries'.
	ov := spec.ApplyPlatformOverride(plat.OS, plat.Arch, plat.Env)
	if ov.Extract != "" && len(ov.Binaries) > 0 {
		return fmt.Errorf("spec %q sets both 'extract' and 'binaries': they are mutually exclusive", specName)
	}
	if err := checkPathDir(ov); err != nil {
		return fmt.Errorf("spec %q: %w", specName, err)
	}
	// Only the user's own recipes may read local files, not registry ones.
	local := isLocalSource(ov)
	if local && spec.Origin != config.OriginUser {
		return fmt.Errorf("spec %q: a file:// source is only allowed in the manifest's own [specs]", specName)
	}

	// Warn if the spec configures no verification: the download cannot be
	// validated (integrity/signature). Verification is the main security
	// feature, so its absence must stay visible. In strict mode it is fatal.
	// The npm backend always verifies the sha512 the registry records. A local
	// file is the user's own, so it gets no warning, but strict mode still
	// refuses it.
	if !spec.Verify.Enabled() && spec.Backend != "npm" {
		if hooks.RequireVerify {
			return fmt.Errorf("%q has no verification configured and strict verification is on (--require-verify or PAQ_REQUIRE_VERIFY): refusing to install it", specName)
		}
		if !local {
			warn(fmt.Sprintf("%q has no verification configured: integrity and signature cannot be checked", specName))
		}
	}

	client := hooks.HTTPClient
	if client == nil {
		client = download.NewClient()
	}
	// fetch gets url into a temp file; only a local recipe can use file://.
	fetch := func(url string, progress download.ProgressFn) (string, error) {
		if local && strings.HasPrefix(url, fileScheme) {
			return copyLocal(url)
		}
		return download.ToTemp(ctx, client, url, progress)
	}

	// 2. Resolve the version
	//   - version omitted → the spec's default_version; if absent, "latest"
	//   - "latest"        → live resolution via strategy/backend (no fallback)
	//   - "x.y.z"         → explicit pin
	if hooks.IgnoreLock {
		info(fmt.Sprintf("Resolving version for %s...", appName)) // already announced by upgrade
	} else {
		step(fmt.Sprintf("Resolving version for %s...", appName))
	}
	var versionProvider version.Provider
	// resolvedLive marks that this run actually performed a live "latest"
	// resolution (as opposed to reusing a lock entry or a fixed/default
	// version, both already deterministic): only then is there a new result
	// worth pinning in paq.lock.toml once the install succeeds.
	resolvedLive := false
	// usedLock marks that the version came from a paq.lock.toml entry, and
	// lockedSHA256 is the hash that entry recorded for this platform, if any:
	// the downloaded archive must match it.
	usedLock := false
	var lockedSHA256 string
	switch {
	case app.Version == "" && spec.DefaultVersion != "":
		versionProvider = version.PinProvider{Version: spec.DefaultVersion, TagTemplate: spec.Tag}
	case app.TracksLatest(spec):
		if locked, ok := lockedEntryFor(cfg, appName); ok && !hooks.IgnoreLock {
			dbg("using version %s (tag %q) locked in paq.lock.toml for %q", locked.Version, locked.Tag, appName)
			usedLock = true
			lockedSHA256 = locked.SHA256ByPlatform[plat.Key()]
			if locked.Tag != "" {
				versionProvider = version.FixedProvider{Version: locked.Version, Tag: locked.Tag}
			} else {
				// Entries written before the tag was recorded.
				versionProvider = version.PinProvider{Version: locked.Version, TagTemplate: spec.Tag}
			}
		} else {
			req := version.LatestRequest{
				Strategy:   spec.LatestStrategy,
				Backend:    spec.Backend,
				Repo:       spec.Repo,
				Package:    spec.Package,
				Source:     spec.Source,
				ArchPkg:    spec.ArchPkg,
				URL:        spec.LatestURL,
				Selector:   spec.LatestJSON,
				HTTPClient: client,
			}
			minAge, explicitAge, aerr := version.ResolveMinimumAge(cfg.MinimumReleaseAgeOverride, app.MinimumReleaseAge, spec.MinimumReleaseAge, cfg.Defaults.MinimumReleaseAge)
			if aerr != nil {
				return fmt.Errorf("spec %q: invalid minimum_release_age: %w", specName, aerr)
			}
			if spec.LatestStrategy == "" && (spec.Backend == "github" || spec.Backend == "npm") {
				req.MinimumAge = minAge
			} else if explicitAge {
				warn(fmt.Sprintf("%q: minimum_release_age is not supported for backend %q, ignoring", specName, spec.Backend))
			}
			versionProvider = version.LatestProvider(req)
			resolvedLive = true
		}
	default:
		versionProvider = version.PinProvider{Version: app.Version, TagTemplate: spec.Tag}
	}

	dbg("version provider: %T (repo=%q)", versionProvider, spec.Repo)
	ver, tag, err := versionProvider.Resolve(ctx)
	if err != nil {
		if errors.Is(err, version.ErrLatestNotImplemented) && spec.DefaultVersion != "" {
			return fmt.Errorf("%q has no \"latest\" strategy: omit the version to use the default %s, or pin an explicit version", specName, spec.DefaultVersion)
		}
		return fmt.Errorf("resolve version: %w", err)
	}
	info(fmt.Sprintf("Version: %s (tag: %s)", ver, tag))

	// 3. Build the template variables.
	versionMajor, versionMinor, versionPatch := version.Parse(ver)
	versionBuild := version.Build(tag)

	spec, vars, err := ResolveVars(cfg, plat, spec, app)
	if err != nil {
		return err
	}
	vars.Version = ver
	vars.VersionMajor = versionMajor
	vars.VersionMinor = versionMinor
	vars.VersionPatch = versionPatch
	vars.VersionBuild = versionBuild

	// FEATURE-1: skip if already installed (unless --force). The record alone
	// is not enough: a restored CI cache or a broken image can keep the state
	// DB while the files are gone, so a record whose paths are missing on
	// disk (the drift `paq doctor` reports) is reinstalled. So is a local file
	// that changed since: a rebuild keeps the same version.
	if !hooks.Force {
		if st, lerr := state.Load(); lerr == nil {
			if rec, exists := st.Get(appName, ver); exists {
				if gone := rec.MissingPaths(); len(gone) > 0 {
					warn(fmt.Sprintf("%s %s is recorded as installed but missing on disk (%s): reinstalling", appName, ver, strings.Join(gone, ", ")))
				} else if local && localChanged(spec, vars, rec.SHA256, warn) {
					info(fmt.Sprintf("%s %s changed since it was installed: reinstalling", appName, ver))
				} else {
					ok(fmt.Sprintf("%s %s is already installed (use --force to reinstall)", appName, ver))
					if hooks.OnResult != nil {
						hooks.OnResult(Result{Version: ver, Dest: rec.Dest, AlreadyInstalled: true})
					}
					return nil
				}
			}
		}
	}

	// 5. Resolve dest. If the app doesn't specify one, derive the default from
	// the spec and the user-configured base directories ([defaults]).
	dest, err := resolveDest(cfg, app, spec, appName, vars)
	if err != nil {
		return err
	}

	// 6. Resolve the artifact URL.
	info(fmt.Sprintf("Resolving download URL for %s...", appName))

	// matchedAsset is the name of the release asset the github backend picked:
	// spec.Asset may be a glob, so its expansion is not necessarily the name.
	var downloadURL, matchedAsset string
	switch spec.Backend {
	case "github":
		gb := backend.GitHubBackend{Repo: spec.Repo, Asset: spec.Asset, HTTPClient: client}
		downloadURL, matchedAsset, err = gb.ResolveAsset(ctx, tag, vars)
	case "url":
		ub := backend.URLBackend{Source: spec.Source}
		downloadURL, err = ub.Resolve(vars)
	case "npm":
		nb := backend.NpmBackend{Package: spec.Package, HTTPClient: client}
		var integrity string
		downloadURL, integrity, err = nb.Resolve(ctx, ver, plat.OS, plat.Arch, plat.Env)
		// The registry's integrity is checked like a verify.sha512 literal.
		if spec.Verify.SHA512 == "" {
			spec.Verify.SHA512 = integrity
		}
	default:
		err = fmt.Errorf("unknown backend: %q", spec.Backend)
	}
	if err != nil {
		return fmt.Errorf("resolve download URL: %w", err)
	}
	info(fmt.Sprintf("URL: %s", downloadURL))
	dbg("resolved: os=%q arch=%q env=%q dest=%q", vars.OS, vars.Arch, vars.Env, dest)

	// Variables for asset names.
	assetName := filepath.Base(downloadURL)
	if vars.Extra == nil {
		vars.Extra = make(map[string]string)
	}
	// {{asset}} defaults to the URL's basename: useful for the "url" backend
	// (e.g. maven) where there's no explicit asset field.
	vars.Extra["asset"] = assetName
	// Resolve the asset name from the template and add it to vars.Extra so
	// that {{asset}} is available in subsequent templates (e.g. sha256_asset).
	if matchedAsset != "" {
		assetName = matchedAsset
		vars.Extra["asset"] = matchedAsset
	} else if spec.Asset != "" {
		name, err2 := template.Resolve(spec.Asset, vars)
		if err2 != nil {
			return fmt.Errorf("resolve asset name: %w", err2)
		}
		assetName = name
		vars.Extra["asset"] = name
	}
	dbg("asset name: %q", assetName)

	if hooks.DryRun {
		plan := &Plan{URL: downloadURL, Checks: plannedChecks(spec, lockedSHA256 != "")}
		switch {
		case spec.Extract != "":
			plan.Paths = []string{dest}
		case len(spec.Binaries) > 0:
			bins, err := resolveBinaries(spec, vars, assetName)
			if err != nil {
				return err
			}
			for _, b := range bins {
				plan.Paths = append(plan.Paths, filepath.Join(dest, b.To))
			}
		default:
			if !hooks.Force {
				if err := checkDestSafeToReplace(dest); err != nil {
					return err
				}
			}
			plan.Paths = []string{dest}
			if len(spec.Links) > 0 && plat.OS != "windows" {
				binDir, err := linksDir(cfg)
				if err != nil {
					return err
				}
				for _, l := range spec.Links {
					plan.Links = append(plan.Links, filepath.Join(binDir, filepath.Base(filepath.FromSlash(l))))
				}
			}
		}
		if hooks.OnResult != nil {
			hooks.OnResult(Result{Version: ver, Dest: dest, Plan: plan})
		}
		return nil
	}

	// resolveAuxURL builds the URL of an auxiliary asset (checksum, signature)
	// in a backend-aware way. For the "github" backend the download URL may be
	// the asset's API endpoint (…/releases/assets/{id}), which doesn't contain
	// the file name: the auxiliary asset is therefore resolved by name through
	// the backend. For other backends the URL contains the file name and it's enough
	// to substitute it.
	resolveAuxURL := func(auxName string) (string, error) {
		if spec.Backend == "github" {
			gb := backend.GitHubBackend{Repo: spec.Repo, Asset: auxName, HTTPClient: client}
			return gb.Resolve(ctx, tag, vars)
		}
		return buildAuxURL(downloadURL, assetName, auxName)
	}

	// 7. Download checksum/signature files (if configured).
	var checksumPath, checksum512Path, sigPath, cosignSigPath string
	defer func() {
		if checksumPath != "" {
			os.Remove(checksumPath)
		}
		if checksum512Path != "" {
			os.Remove(checksum512Path)
		}
		if sigPath != "" {
			os.Remove(sigPath)
		}
		if cosignSigPath != "" {
			os.Remove(cosignSigPath)
		}
	}()

	if spec.Verify.SHA256Asset != "" || spec.Verify.SHA256URL != "" {
		var checksumURL string
		if spec.Verify.SHA256URL != "" {
			// Absolute URL: the checksum lives somewhere else entirely (another
			// host, an API endpoint), so it is not derived from the asset URL.
			checksumURL, err = template.Resolve(spec.Verify.SHA256URL, vars)
			if err != nil {
				return fmt.Errorf("resolve sha256_url: %w", err)
			}
		} else {
			sha256AssetName, err2 := template.Resolve(spec.Verify.SHA256Asset, vars)
			if err2 != nil {
				return fmt.Errorf("resolve sha256_asset: %w", err2)
			}
			checksumURL, err2 = resolveAuxURL(sha256AssetName)
			if err2 != nil {
				return fmt.Errorf("resolve sha256_asset URL: %w", err2)
			}
		}
		info("Downloading checksum file...")
		dbg("sha256 checksum URL: %s", checksumURL)
		checksumPath, err = fetch(checksumURL, nil)
		if err != nil {
			return fmt.Errorf("download checksum: %w", err)
		}
		dbg("sha256 checksum saved to %s", checksumPath)
	}

	if spec.Verify.SHA512Asset != "" {
		sha512AssetName, err2 := template.Resolve(spec.Verify.SHA512Asset, vars)
		if err2 != nil {
			return fmt.Errorf("resolve sha512_asset: %w", err2)
		}
		checksum512URL, err2 := resolveAuxURL(sha512AssetName)
		if err2 != nil {
			return fmt.Errorf("resolve sha512_asset URL: %w", err2)
		}
		info("Downloading checksum file...")
		dbg("sha512 checksum URL: %s", checksum512URL)
		checksum512Path, err = fetch(checksum512URL, nil)
		if err != nil {
			return fmt.Errorf("download checksum: %w", err)
		}
		dbg("sha512 checksum saved to %s", checksum512Path)
	}

	if spec.Verify.Minisign.PublicKey != "" && spec.Verify.Minisign.SignedAsset != "" {
		sigAssetName, err2 := template.Resolve(spec.Verify.Minisign.SignedAsset, vars)
		if err2 != nil {
			return fmt.Errorf("resolve signed_asset: %w", err2)
		}
		sigURL, err2 := resolveAuxURL(sigAssetName)
		if err2 != nil {
			return fmt.Errorf("resolve signed_asset URL: %w", err2)
		}
		info("Downloading signature file...")
		dbg("minisign signature URL: %s", sigURL)
		sigPath, err = fetch(sigURL, nil)
		if err != nil {
			return fmt.Errorf("download signature: %w", err)
		}
		dbg("signature saved to %s", sigPath)
	}

	var cosignPath string // external cosign, for keyless signatures and attestations
	if needsCosign {
		found, err2 := EnsureCosign(ctx, cfg, client, hooks.CosignMissing, step, warn)
		if err2 != nil {
			return err2
		}
		cosignPath = found.Path
		dbg("cosign: %s (%s) %s", found.Path, found.Origin, found.Version)
	}

	var cosignPolicy verify.CosignIdentity // resolved policy of a keyless signature
	if c := spec.Verify.Cosign; c.Signature != "" || c.Bundle != "" {
		if c.Keyless() {
			var err2 error
			cosignPolicy.Issuer, err2 = template.Resolve(c.CertificateOIDCIssuer, vars)
			if err2 == nil {
				cosignPolicy.Identity, err2 = template.Resolve(c.CertificateIdentity, vars)
			}
			if err2 == nil {
				cosignPolicy.IdentityRegexp, err2 = template.Resolve(c.CertificateIdentityRegexp, vars)
			}
			if err2 != nil {
				return fmt.Errorf("resolve cosign certificate policy: %w", err2)
			}
		}
		asset := c.Signature
		if asset == "" {
			asset = c.Bundle
		}
		cosignSigName, err2 := template.Resolve(asset, vars)
		if err2 != nil {
			return fmt.Errorf("resolve cosign signature: %w", err2)
		}
		cosignSigURL, err2 := resolveAuxURL(cosignSigName)
		if err2 != nil {
			return fmt.Errorf("resolve cosign signature URL: %w", err2)
		}
		info("Downloading cosign signature...")
		dbg("cosign signature URL: %s", cosignSigURL)
		cosignSigPath, err = fetch(cosignSigURL, nil)
		if err != nil {
			return fmt.Errorf("download cosign signature: %w", err)
		}
		dbg("cosign signature saved to %s", cosignSigPath)
	}

	if !spec.Verify.Enabled() {
		dbg("no verification configured for this spec")
	}

	// checkCosign verifies the downloaded cosign signature or bundle of target.
	checkCosign := func(target string) error {
		c := spec.Verify.Cosign
		info("Verifying cosign signature...")
		var err error
		switch {
		case c.Signature != "":
			err = verify.CheckCosignKey(target, cosignSigPath, c.PublicKey)
		case c.PublicKey != "":
			err = verify.CheckCosignKeyBundle(target, cosignSigPath, c.PublicKey)
		default:
			err = verify.CheckCosignBundle(ctx, cosignPath, target, cosignSigPath, cosignPolicy)
		}
		if err != nil {
			return fmt.Errorf("signature verification failed: %w", err)
		}
		info("Cosign signature OK")
		return nil
	}

	// 8. Verify the checksum's minisign signature (BEFORE downloading the artifact).
	if spec.Verify.Minisign.PublicKey != "" && sigPath != "" && checksumPath != "" {
		info("Verifying signature...")
		if err := verify.CheckMinisign(checksumPath, sigPath, spec.Verify.Minisign.PublicKey); err != nil {
			return fmt.Errorf("signature verification failed: %w", err)
		}
		info("Signature OK")
	}
	// The cosign signature of the checksum document is checked here too; one
	// of the artifact itself can only be checked after step 9.
	if cosignSigPath != "" && checksumPath != "" {
		if err := checkCosign(checksumPath); err != nil {
			return err
		}
	}

	verifyPlan := verify.Plan{
		ArtifactName:    assetName,
		SHA256Literal:   spec.Verify.SHA256,
		SHA256AssetPath: checksumPath,
		SHA256Selector:  spec.Verify.SHA256JSON,
		SHA512Literal:   spec.Verify.SHA512,
		SHA512AssetPath: checksum512Path,
		MinisignPubKey:  spec.Verify.Minisign.PublicKey,
		MinisignSigPath: sigPath,
	}

	// 9. Download the artifact, or take it from the download cache
	// (PAQ_DOWNLOAD_CACHE) when its sha256 is known upfront (from the recipe,
	// else from the lock entry) and an archive with that hash is cached. A
	// cached archive goes through exactly the same verification below as a
	// fresh download.
	cacheDir := download.CacheDir()
	if local {
		cacheDir = "" // nothing to save, and every rebuild would add an entry
	}
	var cacheKey string
	if cacheDir != "" {
		cacheKey, err = verifyPlan.ExpectedSHA256()
		if err != nil {
			return err
		}
		if cacheKey == "" {
			cacheKey = lockedSHA256
		}
		dbg("download cache %s, key %q", cacheDir, cacheKey)
	}
	artifactPath, cached := "", false
	if cacheKey != "" {
		artifactPath, cached = download.FromCache(cacheDir, cacheKey)
	}
	if cached {
		ok(fmt.Sprintf("Using cached %s", assetName))
	} else {
		step(fmt.Sprintf("Downloading %s...", assetName))
		artifactPath, err = fetch(downloadURL, progress)
		if err != nil {
			return fmt.Errorf("download artifact: %w", err)
		}
		info(fmt.Sprintf("Downloaded %s", assetName))
	}
	defer os.Remove(artifactPath)
	dbg("artifact saved to %s", artifactPath)

	if cosignSigPath != "" && checksumPath == "" {
		if err := checkCosign(artifactPath); err != nil {
			return err
		}
	}

	// 10. Verify SHA256/SHA512 integrity.
	verifyPlan.ArtifactPath = artifactPath

	// Checksum verification only (minisign already verified above).
	if verifyPlan.SHA256Literal != "" || verifyPlan.SHA256AssetPath != "" ||
		verifyPlan.SHA512Literal != "" || verifyPlan.SHA512AssetPath != "" {
		info("Verifying integrity...")
		verifyPlan.MinisignPubKey = "" // already verified
		verifyPlan.MinisignSigPath = ""
		if err := verify.Run(verifyPlan); err != nil {
			return err
		}
		info("Integrity OK")
	}

	// The lock entry pins this platform's archive, not only its version: a
	// different archive under the same release is refused.
	if lockedSHA256 != "" {
		info("Verifying against paq.lock.toml...")
		if err := verify.CheckFile(artifactPath, lockedSHA256); err != nil {
			return fmt.Errorf("%s does not match the sha256 paq.lock.toml recorded for %s (if upstream really replaced it, `paq lock delete %s` lets the next install re-resolve it): %w", assetName, plat.Key(), appName, err)
		}
		info("Lock sha256 OK")
	}

	// 11. Compute the artifact's SHA256 for the state.
	artifactSHA256, err := filesha256(artifactPath)
	if err != nil {
		warn(fmt.Sprintf("could not hash artifact for the state record: %v", err))
		artifactSHA256 = ""
	}
	dbg("artifact sha256: %s", artifactSHA256)

	// The attestation names the artifact by its digest, so it is checked
	// once the digest is known, before anything is installed.
	if spec.Verify.GitHubAttestation != nil {
		if artifactSHA256 == "" {
			return fmt.Errorf("cannot verify the GitHub attestation: the artifact could not be hashed")
		}
		info("Verifying GitHub attestation...")
		bundles, err := backend.FetchAttestationBundles(ctx, client, attestation.Repo, artifactSHA256)
		if err != nil {
			return fmt.Errorf("fetch GitHub attestations: %w", err)
		}
		dbg("%d attestation(s) found in %s", len(bundles), attestation.Repo)
		if err := verify.CheckGitHubAttestations(ctx, cosignPath, artifactPath, bundles, attestation); err != nil {
			return fmt.Errorf("attestation verification failed: %w", err)
		}
		info("GitHub attestation OK")
	}

	// Every check passed: keep the archive for later runs.
	if cacheDir != "" && !cached && artifactSHA256 != "" {
		if err := download.ToCache(cacheDir, artifactPath, artifactSHA256); err != nil {
			warn(fmt.Sprintf("could not store %s in the download cache: %v", assetName, err))
		} else {
			dbg("artifact stored in the download cache as %s", artifactSHA256)
		}
	}

	// 12. Install.
	info(fmt.Sprintf("Installing to %s...", dest))
	dbg("install: archive=%q strip_components=%d subdir=%q extract=%q chmod=%q", spec.Archive, spec.StripComponents, spec.Subdir, spec.Extract, spec.Chmod)
	archiveOpts := archive.ExtractOpts{
		StripComponents: spec.StripComponents,
		Subdir:          spec.Subdir,
	}

	chmod := spec.Chmod
	if app.Chmod != "" {
		chmod = app.Chmod
	}

	var kind string
	var installedFiles, links []string
	var pathDir string
	switch {
	case spec.Extract != "":
		// Dest is a file.
		kind = "file"
		extractName, err2 := template.Resolve(spec.Extract, vars)
		if err2 != nil {
			return fmt.Errorf("resolve extract: %w", err2)
		}
		if err := InstallFile(artifactPath, spec.Archive, extractName, dest, chmod); err != nil {
			return fmt.Errorf("install file: %w", err)
		}
	case len(spec.Binaries) > 0:
		// Dest is a directory (bin dir); each binary becomes a file inside it.
		// Works both with an archive (extraction by basename) and without one
		// (the downloaded artifact is the executable, e.g. binaries with os/arch/version in the name).
		kind = "binaries"
		bins, err2 := resolveBinaries(spec, vars, assetName)
		if err2 != nil {
			return err2
		}
		installedFiles, err = InstallBinaries(artifactPath, spec.Archive, bins, dest, chmod, archiveOpts)
		if err != nil {
			return fmt.Errorf("install binaries: %w", err)
		}
	default:
		// Dest is a directory.
		kind = "dir"
		if !hooks.Force {
			if err := checkDestSafeToReplace(dest); err != nil {
				return err
			}
		}
		if err := InstallDir(artifactPath, spec.Archive, dest, archiveOpts); err != nil {
			return fmt.Errorf("install dir: %w", err)
		}
		binDir, err2 := linksDir(cfg)
		if err2 != nil {
			return err2
		}
		if links, err = createLinks(spec.Links, dest, binDir, warn); err != nil {
			return err
		}
		if spec.PathDir != "" {
			pathDir = filepath.Join(dest, filepath.FromSlash(spec.PathDir))
			if fi, err := os.Stat(pathDir); err != nil || !fi.IsDir() {
				warn(fmt.Sprintf("path_dir %q is not a directory in %s: ignoring it", spec.PathDir, dest))
				pathDir = ""
			}
		}
	}
	// A binary whose dynamic loader is missing installs fine but cannot run
	// (e.g. a glibc build on Alpine): say so now rather than at first use.
	executables := installedFiles
	if kind == "file" {
		executables = []string{dest}
	}
	for _, f := range executables {
		if loader := missingLoader(f); loader != "" {
			msg := fmt.Sprintf("%s needs the dynamic loader %s, which is not on this system: it will not run", f, loader)
			if plat.Env == "musl" {
				msg += " (a glibc build on a musl system: use a musl build of the tool, via an [x.musl] recipe block, or install gcompat)"
			}
			warn(msg)
		}
	}

	// 13. Record in the state DB (under a mutex to avoid races with other
	// parallel goroutines). Done before announcing success: the files are on
	// disk either way, but if this fails, the tool is not yet trackable by
	// ls/which/uninstall/upgrade — not a state worth calling "Installed ✓".
	if err := state.Update(func(st *state.State) error {
		st.Record(state.InstalledApp{
			Name:         appName,
			Version:      ver,
			Kind:         kind,
			Dest:         dest,
			Files:        installedFiles,
			ExternalDirs: externalDirs,
			Links:        links,
			PathDir:      pathDir,
			Source:       downloadURL,
			SHA256:       artifactSHA256,
			InstalledAt:  time.Now().UTC(),
		})
		return nil
	}); err != nil {
		return fmt.Errorf("save state: %w", err)
	}
	dbg("state record saved: name=%q version=%q kind=%q", appName, ver, kind)

	ok(fmt.Sprintf("Installed %s %s → %s", appName, ver, dest))

	// A cosign installed as a regular tool takes precedence over paq's private
	// copy, which is therefore no longer needed.
	if specName == "cosign" {
		if err := RemovePrivateCosign(); err != nil {
			dbg("could not remove the private cosign copy: %v", err)
		}
	}

	// Pin the freshly-resolved version in paq.lock.toml, so a later `paq
	// install` (this machine or another sharing the manifest+lockfile)
	// reproduces it instead of re-resolving "latest" and possibly landing on
	// a newer release. Only when this run actually did that live resolution,
	// or reused a lock entry that has no hash for this platform yet: an entry
	// already pinning this platform needs no rewrite.
	if app.TracksLatest(spec) && (resolvedLive || (usedLock && lockedSHA256 == "" && artifactSHA256 != "")) {
		var sums map[string]string
		if artifactSHA256 != "" {
			sums = map[string]string{plat.Key(): artifactSHA256}
		}
		if err := config.WriteLockEntry(appName, config.LockEntry{Version: ver, Tag: tag, SHA256ByPlatform: sums}); err != nil {
			warn(fmt.Sprintf("could not update paq.lock.toml: %v", err))
		} else {
			dbg("lock entry updated: %s = %s", appName, ver)
		}
	}

	if hooks.OnResult != nil {
		hooks.OnResult(Result{Version: ver, Dest: dest})
	}
	return nil
}

// resolveDest returns the absolute destination of app for the version in vars.
// spec is the platform-overridden recipe.
func resolveDest(cfg *config.Config, app config.AppEntry, spec config.Spec, appName string, vars template.Vars) (string, error) {
	destTemplate := app.Dest
	if destTemplate == "" {
		destTemplate = config.DefaultDest(spec, appName, cfg.Defaults)
	}
	dest, err := template.Resolve(destTemplate, vars)
	if err != nil {
		return "", fmt.Errorf("resolve dest: %w", err)
	}
	dest, err = expandHome(dest)
	if err != nil {
		return "", fmt.Errorf("resolve dest: %w", err)
	}
	dest, err = config.AbsDest(dest)
	if err != nil {
		return "", fmt.Errorf("resolve dest: %w", err)
	}
	return dest, nil
}

// ManifestDest returns where the manifest's entry for appName puts version
// ver, so a caller can tell that installation from one made elsewhere with
// --dest. A destination using {{version_build}} cannot be known from the
// version alone, and resolves with an empty one.
func ManifestDest(cfg *config.Config, appName, ver string) (string, error) {
	app := cfg.Apps[appName]
	specName := app.Use
	if specName == "" {
		specName = appName
	}
	spec, vars, err := ResolveVars(cfg, platform.Detect(), cfg.Specs[specName], app)
	if err != nil {
		return "", err
	}
	vars.Version = ver
	vars.VersionMajor, vars.VersionMinor, vars.VersionPatch = version.Parse(ver)
	return resolveDest(cfg, app, spec, appName, vars)
}

// resolveBinaries resolves the names of a multi-binary recipe: what to look
// for in the archive and what to install it as.
func resolveBinaries(spec config.Spec, vars template.Vars, assetName string) ([]ResolvedBinary, error) {
	bins := make([]ResolvedBinary, 0, len(spec.Binaries))
	for _, b := range spec.Binaries {
		var from, to string
		var err error
		if b.From != "" {
			from, err = template.Resolve(b.From, vars)
			if err != nil {
				return nil, fmt.Errorf("resolve binary from %q: %w", b.From, err)
			}
		}
		if b.To != "" {
			to, err = template.Resolve(b.To, vars)
			if err != nil {
				return nil, fmt.Errorf("resolve binary to %q: %w", b.To, err)
			}
		}
		// Default for the installed name: From's basename, or (bare
		// download with no From) the name of the downloaded asset.
		if to == "" {
			if from != "" {
				to = filepath.Base(from)
			} else {
				to = assetName
				if spec.Archive == "gz" {
					to = strings.TrimSuffix(to, ".gz")
				}
			}
		}
		bins = append(bins, ResolvedBinary{From: from, To: to})
	}
	return bins, nil
}

// linksDir returns the directory a recipe's links are created in: the
// default bin directory, resolved.
func linksDir(cfg *config.Config) (string, error) {
	binDir, _ := config.DefaultDestRoots(cfg.Defaults)
	binDir, err := expandHome(binDir)
	if err != nil {
		return "", fmt.Errorf("resolve bin dir: %w", err)
	}
	if binDir, err = config.AbsDest(binDir); err != nil {
		return "", fmt.Errorf("resolve bin dir: %w", err)
	}
	return binDir, nil
}

// plannedChecks names the verifications an install of spec goes through;
// locked reports whether paq.lock.toml pins this platform's archive.
func plannedChecks(spec config.Spec, locked bool) []string {
	v := spec.Verify
	var checks []string
	add := func(on bool, name string) {
		if on {
			checks = append(checks, name)
		}
	}
	add(v.SHA256 != "" || v.SHA256Asset != "" || v.SHA256URL != "", "sha256")
	add(v.SHA512 != "" || v.SHA512Asset != "", "sha512")
	add(v.Minisign.PublicKey != "", "minisign")
	add(v.Cosign.Signature != "" || v.Cosign.Bundle != "", "cosign")
	add(v.GitHubAttestation != nil, "github-attestation")
	add(locked, "lockfile")
	return checks
}

// ResolveVars applies the spec's/app's platform overrides (arch/os/env) and
// expands the meta-templates (e.g. rust_target) for the detected platform
// plat. It returns the platform-overridden spec (per-OS/per-OS-arch override
// applied) and the resulting template.Vars, with the Version* fields left
// zero-valued: callers that have a resolved version must set them afterward.
func ResolveVars(cfg *config.Config, plat platform.Defaults, spec config.Spec, app config.AppEntry) (config.Spec, template.Vars, error) {
	// Apply the spec's per-OS / per-OS-arch override (e.g. jdk has [jdk.darwin],
	// micro has [micro.darwin.amd64]) and, on musl, its [x.musl] block.
	spec = spec.ApplyPlatformOverride(plat.OS, plat.Arch, plat.Env)

	// Apply the spec's arch/os override (maps [ripgrep.arch]).
	resolvedArch := platform.ApplyMap(spec.Arch, plat.Arch, plat.Arch)
	resolvedOS := platform.ApplyMap(spec.OS, plat.OS, plat.OS)

	// Apply the app manifest override (takes precedence over the spec).
	if app.Arch != nil {
		resolvedArch = platform.ApplyMap(app.Arch, plat.Arch, resolvedArch)
	}
	if app.OS != nil {
		resolvedOS = platform.ApplyMap(app.OS, plat.OS, resolvedOS)
	}
	resolvedEnv := platform.ApplyMap(spec.Env, plat.Env, plat.Env)
	// Per-arch env override (keyed by canonical arch); refines spec.Env.
	resolvedEnv = platform.ApplyMap(spec.EnvArch, plat.Arch, resolvedEnv)
	if app.Env != nil {
		resolvedEnv = platform.ApplyMap(app.Env, plat.Env, resolvedEnv)
	}

	vars := template.Vars{
		OS:     resolvedOS,
		Arch:   resolvedArch,
		Vendor: plat.Vendor,
		Env:    resolvedEnv,
		Ext:    plat.Ext,
	}

	globalMT, osMT := loadTemplates(cfg, spec)
	vars, err := template.Expand(globalMT, osMT, plat.OS, vars)
	if err != nil {
		return spec, vars, fmt.Errorf("expand meta-templates: %w", err)
	}
	return spec, vars, nil
}

// loadTemplates extracts the global and per-OS meta-templates from the config
// and the spec. Global templates (from templates.toml) have lower priority;
// the spec's templates override them.
func loadTemplates(cfg *config.Config, spec config.Spec) (template.MetaTemplates, map[string]template.MetaTemplates) {
	global := make(template.MetaTemplates)
	osOverrides := make(map[string]template.MetaTemplates)

	// 1. Global templates from templates.toml.
	for k, v := range cfg.GlobalTemplates {
		global[k] = v
	}
	for os, mt := range cfg.GlobalTemplatesOS {
		if osOverrides[os] == nil {
			osOverrides[os] = make(template.MetaTemplates)
		}
		for k, v := range mt {
			osOverrides[os][k] = v
		}
	}

	// 2. Templates from the spec (override the globals).
	for k, v := range spec.Templates {
		global[k] = v
	}
	for os, mt := range spec.TemplatesOS {
		if osOverrides[os] == nil {
			osOverrides[os] = make(template.MetaTemplates)
		}
		for k, v := range mt {
			osOverrides[os][k] = v
		}
	}

	return global, osOverrides
}

// buildAuxURL builds the URL of an auxiliary asset (checksum, signature) by
// substituting the main asset's name with the auxiliary one in the URL.
func buildAuxURL(downloadURL, assetName, auxName string) (string, error) {
	if !strings.HasSuffix(downloadURL, assetName) {
		return "", fmt.Errorf("cannot derive %q: download URL %q does not end with asset name %q", auxName, downloadURL, assetName)
	}
	return strings.TrimSuffix(downloadURL, assetName) + auxName, nil
}

// checkDestSafeToReplace fails if dest exists, is a non-empty directory, and
// is not recorded in the state DB as the destination of a previous install.
// It guards against a manifest typo (e.g. dest = "~/.local") wiping out an
// unrelated directory; --force (handled by the caller) remains the escape hatch.
func checkDestSafeToReplace(dest string) error {
	info, err := os.Stat(dest)
	if err != nil {
		return nil // doesn't exist: nothing to protect
	}
	if !info.IsDir() {
		return nil // InstallDir's rename swap handles this; bounded blast radius
	}
	entries, err := os.ReadDir(dest)
	if err != nil || len(entries) == 0 {
		return nil // empty (or unreadable): nothing valuable to lose
	}

	st, err := state.Load()
	if err != nil {
		st = &state.State{} // load error: treat as not-owned (fail closed)
	}
	if destOwnedByPaq(st, dest) {
		return nil
	}
	return fmt.Errorf("destination %s already exists and was not created by paq: remove it or use --force", dest)
}

// destOwnedByPaq reports whether dest is recorded in the state DB as the
// destination of any installed app (any version).
func destOwnedByPaq(st *state.State, dest string) bool {
	clean := filepath.Clean(dest)
	for _, rec := range st.Packages {
		if filepath.Clean(rec.Dest) == clean {
			return true
		}
	}
	return false
}

// resolveExternalDirs checks a recipe's external_dirs and expands their ~.
// Each must name a directory strictly inside the home directory, written as
// "~/...", so a recipe can't point the uninstall report at arbitrary paths.
func resolveExternalDirs(dirs []string) ([]string, error) {
	var out []string
	for _, d := range dirs {
		rel := strings.TrimPrefix(d, "~/")
		clean := filepath.Clean(filepath.FromSlash(rel))
		if rel == d || clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			return nil, fmt.Errorf("external_dirs entry %q must be a directory inside the home directory, written as ~/<path>", d)
		}
		abs, err := expandHome("~/" + filepath.ToSlash(clean))
		if err != nil {
			return nil, err
		}
		out = append(out, abs)
	}
	return out, nil
}

// expandHome expands a leading ~/ to the user's home directory. It fails
// instead of returning the path unexpanded: a literal "~" reaching the
// installer would create a directory named "~" in the current directory.
func expandHome(path string) (string, error) {
	if !strings.HasPrefix(path, "~/") {
		return path, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("cannot expand ~: %w", err)
	}
	return filepath.Join(home, path[2:]), nil
}

func filesha256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// validateCosign rejects an incomplete or contradictory [verify.cosign]
// block, which would otherwise be skipped or verified against a policy that
// proves nothing.
func validateCosign(c config.CosignConfig) error {
	hasPolicy := c.CertificateIdentity != "" || c.CertificateIdentityRegexp != "" || c.CertificateOIDCIssuer != ""
	switch {
	case c.Signature == "" && c.Bundle == "":
		if c.PublicKey != "" || hasPolicy {
			return fmt.Errorf("verify.cosign requires signature or bundle")
		}
	case c.Signature != "" && c.Bundle != "":
		return fmt.Errorf("verify.cosign signature and bundle are mutually exclusive")
	case c.Signature != "" && c.PublicKey == "":
		return fmt.Errorf("verify.cosign requires both public_key and signature")
	case c.PublicKey != "" && hasPolicy:
		return fmt.Errorf("verify.cosign public_key excludes the certificate_* fields (they apply to keyless bundles)")
	case c.Keyless():
		if c.CertificateOIDCIssuer == "" {
			return fmt.Errorf("verify.cosign keyless bundle requires certificate_oidc_issuer")
		}
		if (c.CertificateIdentity == "") == (c.CertificateIdentityRegexp == "") {
			return fmt.Errorf("verify.cosign keyless bundle requires exactly one of certificate_identity and certificate_identity_regexp")
		}
		if c.CertificateIdentityRegexp != "" && !strings.HasPrefix(c.CertificateIdentityRegexp, "^") {
			return fmt.Errorf("verify.cosign certificate_identity_regexp must be anchored with ^ (cosign matches it anywhere in the identity)")
		}
	}
	return nil
}
