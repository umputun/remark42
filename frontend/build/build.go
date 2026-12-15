package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/evanw/esbuild/pkg/api"
)

// entries are the files the widget is loaded as: each script is bundled into one named after it,
// and the two widgets with styles have a stylesheet of the same name. No script imports a
// stylesheet: remark.css and last-comments.css in the app directory list theirs with @import, in
// the order the rules have to come in, and the build joins each list into one file. Both start
// with their custom properties, so every rule after them can read one. last-comments renders into
// the site's own page, so its palette sits on the widget's node instead of :root, where it would
// replace the page's variables of the same names.
//
// Every entry is written without packages, and a build in which one of them reaches into
// node_modules fails.
var entries = []api.EntryPoint{
	{InputPath: "./app/embed.ts", OutputPath: "embed"},
	{InputPath: "./app/deleteme.ts", OutputPath: "deleteme"},
	{InputPath: "./app/last-comments.css", OutputPath: "last-comments"},
	{InputPath: "./app/last-comments.ts", OutputPath: "last-comments"},
	{InputPath: "./app/remark.css", OutputPath: "remark"},
	{InputPath: "./app/remark.ts", OutputPath: "remark"},
}

// engines is the oldest version of each browser the scripts and styles are written down to. It is
// what the query "defaults, not IE 11, not samsung 12" resolved to when the build moved off
// browserslist in November 2026; Opera Mobile 80 and Samsung Internet 29 from that list run newer
// Chromium than the Chrome named here. Raising a version is a decision to drop its users.
var engines = []api.Engine{
	{Name: api.EngineChrome, Version: "109"},
	{Name: api.EngineEdge, Version: "149"},
	{Name: api.EngineFirefox, Version: "140"},
	{Name: api.EngineIOS, Version: "18.5"},
	{Name: api.EngineOpera, Version: "127"},
	{Name: api.EngineSafari, Version: "26.3"},
}

// lowered lists syntax every engine above reads and the stylesheets still go out without, as they
// always have: nested rules and range media queries are rewritten into their older form, and four
// offsets are not folded into inset. A browser older than the list that still runs the scripts
// keeps its layout, at a cost of a few hundred bytes, as long as it reads cascade layers (Chrome
// and Edge 99, Firefox 97, Safari 15.4): app/remark.css puts every built-in rule in one, which an
// older browser ignores. A nested rule is also written out as one
// selector per parent instead of one :is() over all of them, which matters beyond old browsers:
// :is() takes the weight of its heaviest argument, so the rule would start winning over rules it
// has always lost to.
var lowered = map[string]bool{
	"nesting":         false,
	"is-pseudo-class": false,
	"inset-property":  false,
	"media-range":     false,
}

// options describes one build of the widget from appDir. A development build is not minified,
// carries source maps, and reads NODE_ENV as "development", which makes the
// widget take the address it was loaded from as its instance instead of the placeholder the server
// fills in. Nothing is written: the caller takes the files from the result.
func options(appDir string, dev bool) api.BuildOptions {
	env := "production"
	if dev {
		env = "development"
	}

	sourcemap := api.SourceMapLinked
	if !dev {
		sourcemap = api.SourceMapNone
	}

	return api.BuildOptions{
		EntryPointsAdvanced: entries,
		AbsWorkingDir:       appDir,
		Outdir:              filepath.Join(appDir, "public"),
		// the bundles are loaded as modules and, under their legacy .js names, as classic scripts,
		// so they carry no module syntax and keep their variables to themselves
		Format:       api.FormatIIFE,
		OutExtension: map[string]string{".js": ".mjs"},
		Bundle:       true,
		Platform:     api.PlatformBrowser,
		Engines:      engines,
		Supported:    lowered,
		Tsconfig:     filepath.Join(appDir, "tsconfig.json"),
		// a stylesheet is plain CSS whatever it is called: its class names ship as written, and
		// esbuild would otherwise take one named .module.css for a CSS module and rename them
		Loader: map[string]api.Loader{
			".css":        api.LoaderGlobalCSS,
			".module.css": api.LoaderGlobalCSS,
		},
		Define:           map[string]string{"process.env.NODE_ENV": fmt.Sprintf("%q", env)},
		MinifyWhitespace: !dev,
		MinifySyntax:     !dev,
		// the scripts' own names only: a class or an animation of a stylesheet ships as written
		MinifyIdentifiers: !dev,
		Sourcemap:         sourcemap,
		LogLevel:          api.LogLevelWarning,
		Write:             false,
		// read by refusePackages
		Metafile: true,
	}
}

// compile builds the widget and returns its files by name
func compile(appDir string, dev bool) (map[string][]byte, error) {
	opts := options(appDir, dev)
	result := api.Build(opts)
	if len(result.Errors) > 0 {
		// esbuild has printed each error with its location already
		return nil, fmt.Errorf("build failed with %d error(s)", len(result.Errors))
	}
	return checkedOutputs(opts.Outdir, &result)
}

// checkedOutputs returns the files of a build esbuild reported no error for, once the checks of
// its warnings and its inputs pass
func checkedOutputs(outDir string, result *api.BuildResult) (map[string][]byte, error) {
	if err := refuseMisspelledCSS(result.Warnings); err != nil {
		return nil, err
	}
	if err := refusePackages(result.Metafile); err != nil {
		return nil, err
	}
	return outputs(outDir, result.OutputFiles)
}

// refuseMisspelledCSS fails a build over a property esbuild takes for a misspelling of one it
// knows, colr for color, which it only warns about: the browser drops such a declaration without
// a word, and no other check reads the names of the properties. A name that resembles no known
// property passes, as esbuild says nothing about it.
func refuseMisspelledCSS(warnings []api.Message) error {
	var found []string
	for _, w := range warnings {
		if w.ID != "unsupported-css-property" {
			continue
		}
		where := ""
		if w.Location != nil {
			where = fmt.Sprintf("%s:%d: ", w.Location.File, w.Location.Line)
		}
		found = append(found, where+w.Text)
	}
	if len(found) == 0 {
		return nil
	}
	return fmt.Errorf("a stylesheet misspells a property: %s", strings.Join(found, "; "))
}

// refusePackages fails a build in which an entry bundles a file from node_modules, in its script
// or in its stylesheet. metafile is esbuild's description of the
// build, which lists the files that went into each output.
func refusePackages(metafile string) error {
	var built struct {
		Outputs map[string]struct {
			Inputs map[string]json.RawMessage `json:"inputs"`
		} `json:"outputs"`
	}
	if err := json.Unmarshal([]byte(metafile), &built); err != nil {
		return fmt.Errorf("reading what the build bundled: %w", err)
	}

	var found []string
	for output, described := range built.Outputs {
		if strings.HasSuffix(output, ".map") {
			continue
		}
		for input := range described.Inputs {
			if slices.Contains(strings.Split(input, "/"), "node_modules") {
				found = append(found, fmt.Sprintf("%s bundles %s", path.Base(output), input))
			}
		}
	}
	if len(found) == 0 {
		return nil
	}
	sort.Strings(found)
	return fmt.Errorf("an entry reaches into node_modules: %s", strings.Join(found, "; "))
}

// outputs indexes what a build produced by file name
func outputs(outDir string, produced []api.OutputFile) (map[string][]byte, error) {
	files := make(map[string][]byte, len(produced))
	for _, f := range produced {
		name, err := filepath.Rel(outDir, f.Path)
		if err != nil || strings.HasPrefix(name, "..") {
			return nil, fmt.Errorf("the build produced %s, outside %s", f.Path, outDir)
		}
		files[filepath.ToSlash(name)] = f.Contents
	}
	return files, nil
}

// build writes one production build of the widget into outDir, in place of whatever was there
func build(appDir, outDir string) error {
	files, err := compile(appDir, false)
	if err != nil {
		return err
	}
	// what a previous build left goes first, so a file this one no longer writes is not left
	// behind to be served or embedded
	if err := emptyDir(outDir); err != nil {
		return fmt.Errorf("can't empty %s: %w", outDir, err)
	}
	for name, content := range files {
		target := filepath.Join(outDir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
			return err
		}
		if err := os.WriteFile(target, content, 0o644); err != nil { //nolint:gosec // served to browsers as is
			return err
		}
	}
	return nil
}

func emptyDir(dir string) error {
	names, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return os.MkdirAll(dir, 0o750)
	}
	if err != nil {
		return err
	}
	for _, name := range names {
		if err := os.RemoveAll(filepath.Join(dir, name.Name())); err != nil {
			return err
		}
	}
	return nil
}
