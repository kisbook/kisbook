// Command genassets pre-generates CSS asset bundles (F7.2).
//
// It is a dev-only tool: it compiles the copied SCSS trees with the
// libsass worker (via the reference venv's Python, found by
// assets.DefaultRealDirs) and writes the resulting bundles into
// internal/assets/generated/, which the server binary embeds and
// serves verbatim. The server itself never invokes a SCSS compiler.
//
// Usage (from src/):
//
//	go run ./cmd/genassets          # regenerate generated/*.css + manifest.json
//	go run ./cmd/genassets -check   # exit 1 if generated files are stale
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"kisbook/internal/addons/base"
	"kisbook/internal/addons/web"
	"kisbook/internal/assets"
)

type bundleEntry struct {
	SHA256 string `json:"sha256"`
	Bytes  int    `json:"bytes"`
}

type manifest struct {
	Bundles map[string]bundleEntry `json:"bundles"`
}

func main() {
	outDir := flag.String("out", "internal/assets/generated", "output directory for generated CSS bundles")
	check := flag.Bool("check", false, "verify generated files match a fresh generation; exit 1 if stale")
	flag.Parse()
	if err := run(*outDir, *check); err != nil {
		fmt.Fprintln(os.Stderr, "genassets:", err)
		os.Exit(1)
	}
}

func run(outDir string, check bool) error {
	webFS, err := fs.Sub(web.Static, "static")
	if err != nil {
		return err
	}
	baseFS, err := fs.Sub(base.Static, "static")
	if err != nil {
		return err
	}
	webDir, baseDir := assets.DefaultRealDirs()
	p, err := assets.NewProviderWithDirs(webFS, baseFS, webDir, baseDir)
	if err != nil {
		return err
	}

	generated := map[string][]byte{}
	man := manifest{Bundles: map[string]bundleEntry{}}
	for _, name := range p.BundleNames() {
		_, hasCSS, err := p.BundleKinds(name)
		if err != nil {
			return fmt.Errorf("bundle %s: %w", name, err)
		}
		if !hasCSS {
			continue
		}
		css, err := p.GenerateCSSBundle(name)
		if err != nil {
			return fmt.Errorf("generate %s: %w", name, err)
		}
		// Sub-bundles that are not self-contained (e.g. helpers that
		// rely on variables from an including bundle) fail standalone
		// compilation and produce the bootstrap-fallback output. Never
		// commit that as a prebuilt bundle: skip it (top-level bundles
		// that include it compile correctly and are what clients load).
		if strings.Contains(string(css), "bootstrap fallback (no sass available)") {
			fmt.Printf("skip %s.css (not standalone-compilable; included via top-level bundles)\n", name)
			continue
		}
		sum := sha256.Sum256(css)
		generated[name] = css
		man.Bundles[name] = bundleEntry{SHA256: hex.EncodeToString(sum[:]), Bytes: len(css)}
		fmt.Printf("generated %s.css (%d bytes)\n", name, len(css))
	}
	manifestBytes, err := json.MarshalIndent(man, "", "  ")
	if err != nil {
		return err
	}
	manifestBytes = append(manifestBytes, '\n')

	if check {
		return checkGenerated(outDir, generated, manifestBytes, man)
	}

	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	// Remove stale bundles (renamed/removed bundles, placeholders).
	entries, _ := os.ReadDir(outDir)
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".css" {
			continue
		}
		name := e.Name()[:len(e.Name())-len(".css")]
		if _, ok := generated[name]; !ok {
			if err := os.Remove(filepath.Join(outDir, e.Name())); err != nil {
				return err
			}
			fmt.Printf("removed stale %s\n", e.Name())
		}
	}
	names := make([]string, 0, len(generated))
	for n := range generated {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(outDir, name+".css"), generated[name], 0o644); err != nil {
			return err
		}
	}
	return os.WriteFile(filepath.Join(outDir, "manifest.json"), manifestBytes, 0o644)
}

func checkGenerated(outDir string, generated map[string][]byte, manifestBytes []byte, man manifest) error {
	var stale []string
	rawMan, err := os.ReadFile(filepath.Join(outDir, "manifest.json"))
	if err != nil {
		return fmt.Errorf("stale generated assets: cannot read manifest (%v); run: go run ./cmd/genassets", err)
	}
	var onDisk manifest
	if err := json.Unmarshal(rawMan, &onDisk); err != nil {
		return fmt.Errorf("stale generated assets: bad manifest (%v); run: go run ./cmd/genassets", err)
	}
	if len(onDisk.Bundles) != len(man.Bundles) {
		stale = append(stale, "manifest bundle count differs")
	}
	for name, css := range generated {
		want, ok := onDisk.Bundles[name]
		if !ok {
			stale = append(stale, name+": missing from manifest")
			continue
		}
		sum := sha256.Sum256(css)
		if want.SHA256 != hex.EncodeToString(sum[:]) || want.Bytes != len(css) {
			stale = append(stale, name+": content changed")
			continue
		}
		diskCSS, err := os.ReadFile(filepath.Join(outDir, name+".css"))
		if err != nil {
			stale = append(stale, name+": file missing")
			continue
		}
		sum2 := sha256.Sum256(diskCSS)
		if hex.EncodeToString(sum2[:]) != want.SHA256 {
			stale = append(stale, name+": file does not match manifest hash")
		}
	}
	if len(stale) > 0 {
		sort.Strings(stale)
		return fmt.Errorf("stale generated assets (%v); regenerate: go run ./cmd/genassets", stale)
	}
	fmt.Println("generated assets up to date")
	return nil
}
