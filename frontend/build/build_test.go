package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/evanw/esbuild/pkg/api"
)

// fixture is the smallest app the builder accepts: the four entries, the custom properties of the
// widget and of last comments, the list of stylesheets of each of the two, stylesheets written
// the way the widget's are, and a package the entries must not reach
var fixture = map[string]string{
	"tsconfig.json":                             `{"compilerOptions": {"target": "es6", "strict": true}}`,
	"app/embed.ts":                              `console.log('embed marker');`,
	"app/deleteme.ts":                           `console.log('deleteme marker');`,
	"app/last-comments.ts":                      `import { title } from './shared.ts'; console.log('last-comments marker', title);`,
	"app/styles/custom-properties.css":          `:root { --fixture-color: #123456; }`,
	"app/styles/last-comments-properties.css":   `.remark42__last-comments { --fixture-color: #123456; }`,
	"node_modules/fixture-package/package.json": `{"name": "fixture-package", "main": "index.js"}`,
	"node_modules/fixture-package/index.js":     `console.log('package marker');`,
	// imported by a relative path with its extension, as the widget imports its own modules
	"app/shared.ts": `export const title: string = ['fixture-name', 'fixture-first'].join(' ');`,
	"app/remark.ts": `import { title } from './shared.ts';
const instance = process.env.NODE_ENV === 'development' ? 'development-only marker' : '{% REMARK_URL %}';
console.log('remark marker', title, instance);`,
	// the widget's list names two stylesheets after its custom properties, the other widget's one
	"app/remark.css": `@import './styles/custom-properties.css';
@import './shared.css';
@import './other/spinner.css';
`,
	"app/last-comments.css": `@import './styles/last-comments-properties.css';
@import './shared.css';
`,
	"app/other/spinner.css": `.fixture-spinner { animation: fixture-spin 1s; }
@keyframes fixture-spin { to { opacity: 0; } }`,
	"app/shared.css": `.fixture-name {
  color: var(--fixture-color);
  top: 0;
  right: 0;
  bottom: 0;
  left: 0;

  &:hover { color: red; }

  @media (width >= 448px) { color: blue; }
}

.fixture-first,
.fixture-second.fixture-wide {
  & .fixture-inner { color: green; }
}

.dark .fixture-name { color: white; }

/* what a code highlighter calls punctuation: one letter, as written */
.p { color: gray; }
`,
}

func writeFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range fixture {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path) //nolint:gosec // a file the test has just built
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func listed(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names
}

func mustContain(t *testing.T, name, body string, wanted ...string) {
	t.Helper()
	for _, w := range wanted {
		if !strings.Contains(body, w) {
			t.Errorf("%s has no %q:\n%s", name, w, body)
		}
	}
}

func mustNotContain(t *testing.T, name, body string, unwanted ...string) {
	t.Helper()
	for _, u := range unwanted {
		if strings.Contains(body, u) {
			t.Errorf("%s contains %q:\n%s", name, u, body)
		}
	}
}

func TestBuildProduction(t *testing.T) {
	app := writeFixture(t)
	out := filepath.Join(app, "public")
	// what an earlier build left has to go, or it is served and embedded with the new one
	if err := os.MkdirAll(filepath.Join(out, "old"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "stale.mjs"), []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := build(app, out); err != nil {
		t.Fatal(err)
	}

	want := []string{"deleteme.mjs", "embed.mjs", "last-comments.css", "last-comments.mjs", "remark.css", "remark.mjs"}
	if got := listed(t, out); strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("the build wrote %v, want exactly %v", got, want)
	}

	t.Run("each script carries its own entry and nothing of a development build", func(t *testing.T) {
		for _, name := range []string{"embed", "deleteme", "last-comments", "remark"} {
			js := read(t, filepath.Join(out, name+".mjs"))
			mustContain(t, name+".mjs", js, name+" marker")
			mustNotContain(t, name+".mjs", js, "process.env", "development-only marker", "sourceMappingURL")
		}
	})

	t.Run("the server's placeholder survives for it to fill in", func(t *testing.T) {
		mustContain(t, "remark.mjs", read(t, filepath.Join(out, "remark.mjs")), "{% REMARK_URL %}")
	})

	t.Run("a script is a classic script: no module syntax, and its variables stay its own", func(t *testing.T) {
		declares := regexp.MustCompile(`^"use strict";\s*(var|let|const|function|class)\b`)
		for _, name := range []string{"embed", "deleteme", "last-comments", "remark"} {
			js := read(t, filepath.Join(out, name+".mjs"))
			if !strings.HasPrefix(js, `"use strict";`) || declares.MatchString(js) {
				t.Errorf("%s.mjs declares names in the page's own scope: %.80s", name, js)
			}
			mustNotContain(t, name+".mjs", js, "import ", "import{", "export ", "export{")
		}
		// the one fixture script with variables of its own keeps them inside a function
		if js := read(t, filepath.Join(out, "remark.mjs")); !strings.HasPrefix(js, `"use strict";(()=>{`) {
			t.Errorf("remark.mjs is not wrapped in a function: %.80s", js)
		}
	})

	t.Run("a script's own names are shortened", func(t *testing.T) {
		mustNotContain(t, "remark.mjs", read(t, filepath.Join(out, "remark.mjs")), "instance", "title")
		// and a class name in a script is a string, which stays as written
		mustContain(t, "remark.mjs", read(t, filepath.Join(out, "remark.mjs")), "fixture-name", "fixture-first")
	})

	t.Run("the stylesheet is written down to old browsers, one selector per parent", func(t *testing.T) {
		for _, name := range []string{"remark", "last-comments"} {
			css := read(t, filepath.Join(out, name+".css"))
			mustNotContain(t, name+".css", css, "&", ":is(", "inset:", "width>=", "width >=")
			mustContain(t, name+".css", css, "top:0;right:0;bottom:0;left:0", "(min-width:448px)", ":hover{color:red}")
			// two parents, two selectors, each with its own weight
			if !strings.Contains(css, ".fixture-first .fixture-inner,.fixture-second.fixture-wide .fixture-inner{color:green}") {
				t.Errorf("%s.css does not list the nested rule once per parent:\n%s", name, css)
			}
		}
	})

	t.Run("the custom properties come first", func(t *testing.T) {
		css := read(t, filepath.Join(out, "remark.css"))
		if !strings.HasPrefix(css, ":root{--fixture-color:") {
			t.Errorf("remark.css does not start with the custom properties:\n%s", css)
		}
	})

	t.Run("last comments keeps its custom properties off the host page's root", func(t *testing.T) {
		css := read(t, filepath.Join(out, "last-comments.css"))
		if !strings.HasPrefix(css, ".remark42__last-comments{--fixture-color:") {
			t.Errorf("last-comments.css does not start with its custom properties:\n%s", css)
		}
		mustNotContain(t, "last-comments.css", css, ":root")
	})

}

func TestBuildStylesheets(t *testing.T) {
	app := writeFixture(t)
	out := filepath.Join(app, "public")
	if err := build(app, out); err != nil {
		t.Fatal(err)
	}
	remark, last := read(t, filepath.Join(out, "remark.css")), read(t, filepath.Join(out, "last-comments.css"))

	t.Run("class and animation names ship as written", func(t *testing.T) {
		mustContain(t, "remark.css", remark, ".fixture-name{", ".dark .fixture-name{color:#fff}", ".p{color:gray}",
			".fixture-spinner{animation:fixture-spin 1s}", "@keyframes fixture-spin{")
	})

	t.Run("a stylesheet is joined from the files its list names, in the order it names them", func(t *testing.T) {
		properties, shared, spinner := strings.Index(remark, ":root{"), strings.Index(remark, ".fixture-name{"), strings.Index(remark, ".fixture-spinner{")
		if properties != 0 || shared < properties || spinner < shared {
			t.Errorf("remark.css is not its three files in order:\n%s", remark)
		}
		// the first file of the list goes before the second, also when the names sort the other way
		swappedApp := writeFixture(t)
		if err := os.WriteFile(filepath.Join(swappedApp, "app", "remark.css"),
			[]byte("@import './styles/custom-properties.css';\n@import './other/spinner.css';\n@import './shared.css';\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		files, err := compile(swappedApp, false)
		if err != nil {
			t.Fatal(err)
		}
		swapped := string(files["remark.css"])
		if strings.Index(swapped, ".fixture-spinner{") > strings.Index(swapped, ".fixture-name{") {
			t.Errorf("remark.css does not follow the order of its list:\n%s", swapped)
		}
	})

	t.Run("a file reaches only the stylesheet that lists it", func(t *testing.T) {
		mustContain(t, "last-comments.css", last, ".fixture-name{")
		mustNotContain(t, "last-comments.css", last, "fixture-spin")
	})

	t.Run("the same sources build the same files", func(t *testing.T) {
		again := filepath.Join(t.TempDir(), "public")
		if err := build(app, again); err != nil {
			t.Fatal(err)
		}
		for _, name := range listed(t, again) {
			if read(t, filepath.Join(out, name)) != read(t, filepath.Join(again, name)) {
				t.Errorf("%s differs between two builds of the same sources", name)
			}
		}
	})
}

// a stylesheet named as a CSS module is still plain CSS: esbuild's own reading of the name would
// rename its classes, and the scripts write them as they are in the file
func TestBuildKeepsTheNamesOfAStylesheetCalledAModule(t *testing.T) {
	app := writeFixture(t)
	for name, content := range map[string]string{
		"app/late.module.css": ".fixture-late { color: pink; }",
		"app/remark.css":      fixture["app/remark.css"] + "@import './late.module.css';\n",
	} {
		if err := os.WriteFile(filepath.Join(app, filepath.FromSlash(name)), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	files, err := compile(app, false)
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, "remark.css", string(files["remark.css"]), ".fixture-late{color:pink}")
}

// a stylesheet reaches a widget only through its list: one a script imports would make a second
// stylesheet of the widget's name, and the build refuses it instead of choosing one
func TestBuildRefusesAStylesheetImportedByAScript(t *testing.T) {
	app := writeFixture(t)
	path := filepath.Join(app, "app", "remark.ts")
	if err := os.WriteFile(path, []byte("import './other/spinner.css';\n"+fixture["app/remark.ts"]), 0o600); err != nil {
		t.Fatal(err)
	}
	opts := options(app, false)
	opts.LogLevel = api.LogLevelSilent
	result := api.Build(opts)
	if len(result.Errors) != 1 || !strings.Contains(result.Errors[0].Text, "remark.css") {
		t.Fatalf("a script importing a stylesheet built with: %+v", result.Errors)
	}
}

func TestBuildDevelopment(t *testing.T) {
	files, err := compile(writeFixture(t), true)
	if err != nil {
		t.Fatal(err)
	}

	remark := string(files["remark.mjs"])
	mustContain(t, "remark.mjs", remark, "sourceMappingURL=remark.mjs.map")
	// NODE_ENV read as "development": the comparison is settled at build time, in favor of the
	// branch that takes the address the page was loaded from
	mustContain(t, "remark.mjs", remark, `true ? "development-only marker"`)
	mustNotContain(t, "remark.mjs", remark, "process.env")

	// not minified, each file under its own name
	mustContain(t, "remark.css", string(files["remark.css"]), "/* app/shared.css */", ".fixture-name {")
	if len(files["remark.mjs.map"]) == 0 {
		t.Errorf("no source map among %d files", len(files))
	}
}

func TestBuildFailsOnBrokenSource(t *testing.T) {
	app := writeFixture(t)
	out := filepath.Join(app, "public")
	if err := build(app, out); err != nil {
		t.Fatal(err)
	}
	before := read(t, filepath.Join(out, "embed.mjs"))

	if err := os.WriteFile(filepath.Join(app, "app", "embed.ts"), []byte("const = ;"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := build(app, out); err == nil {
		t.Fatal("a source that does not parse built without an error")
	}
	if read(t, filepath.Join(out, "embed.mjs")) != before {
		t.Error("a build that failed replaced the files of the one before it")
	}
}

func TestBuildRefusesAMisspelledCSSProperty(t *testing.T) {
	app := writeFixture(t)
	out := filepath.Join(app, "public")
	if err := build(app, out); err != nil {
		t.Fatal(err)
	}
	before := read(t, filepath.Join(out, "remark.css"))

	// a misspelled property in a component's stylesheet, and one in the list of custom properties
	for _, tc := range []struct{ file, css, property string }{
		{file: "app/other/spinner.css", css: ".fixture-spinner { colr: red; }", property: "colr"},
		{file: "app/styles/custom-properties.css", css: ":root { --fixture-color: #123456; widht: 1px; }", property: "widht"},
	} {
		t.Run(tc.property, func(t *testing.T) {
			path := filepath.Join(app, filepath.FromSlash(tc.file))
			original := read(t, path)
			if err := os.WriteFile(path, []byte(tc.css), 0o600); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
					t.Fatal(err)
				}
			}()

			err := build(app, out)
			if err == nil {
				t.Fatalf("a stylesheet that sets %q built without an error", tc.property)
			}
			for _, want := range []string{tc.property, filepath.Base(tc.file)} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the error does not name %q: %v", want, err)
				}
			}
			if read(t, filepath.Join(out, "remark.css")) != before {
				t.Error("a build that failed replaced the files of the one before it")
			}

			// the development server refuses it too, and keeps serving the build before it
			err = devBuild(t, app, "remark.css")
			if err == nil || !strings.Contains(err.Error(), tc.property) {
				t.Errorf("a development build of a stylesheet that sets %q: %v", tc.property, err)
			}
		})
	}

	// what esbuild reports is a near miss of a property it knows: a name that resembles none
	// builds, and so does the fixture once it is restored
	path := filepath.Join(app, "app", "other", "spinner.css")
	if err := os.WriteFile(path, []byte(read(t, path)+"\n.fixture-spinner { zzqqx: 1px; }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := build(app, out); err != nil {
		t.Fatalf("a property that resembles no known one did not build: %v", err)
	}
}

func TestBuildRefusesAPackageInAnEntry(t *testing.T) {
	// the same import in each entry, which none may make
	const imported = "import 'fixture-package';\n"

	for _, tc := range []struct {
		entry, file string
	}{
		{"last-comments", "app/last-comments.ts"},
		{"embed", "app/embed.ts"},
		{"deleteme", "app/deleteme.ts"},
		{"remark", "app/remark.ts"},
	} {
		for _, dev := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, development build %v", tc.entry, dev), func(t *testing.T) {
				app := writeFixture(t)
				file := filepath.Join(app, filepath.FromSlash(tc.file))
				if err := os.WriteFile(file, []byte(imported+read(t, file)), 0o600); err != nil {
					t.Fatal(err)
				}

				var err error
				if dev {
					err = devBuild(t, app, tc.entry+".mjs")
				} else {
					_, err = compile(app, false)
				}
				if err == nil {
					t.Fatal("the build bundled a package into an entry")
				}
				want := tc.entry + ".mjs bundles node_modules/fixture-package/index.js"
				if !strings.Contains(err.Error(), want) || strings.Count(err.Error(), " bundles ") != 1 {
					t.Errorf("the error has to name the one output and the file, %q, got: %v", want, err)
				}
			})
		}
	}
}

// devBuild builds app the way the development server does, after a first build of the fixture as
// it is, and returns what esbuild reported about the second. A build the server refuses must
// leave the first one being served, which is checked on the script named watched.
func devBuild(t *testing.T, app, watched string) error {
	t.Helper()
	clean := writeFixture(t)
	latest := newBuilt()

	first := options(clean, true)
	first.Plugins = append(first.Plugins, servePlugin(latest, first.Outdir))
	first.LogLevel = api.LogLevelSilent
	if result := api.Build(first); len(result.Errors) > 0 {
		t.Fatalf("the fixture did not build: %v", result.Errors)
	}
	served, ok := latest.file(watched)
	if !ok {
		t.Fatalf("the first build served no %s", watched)
	}

	second := options(app, true)
	second.Plugins = append(second.Plugins, servePlugin(latest, second.Outdir))
	second.LogLevel = api.LogLevelSilent
	result := api.Build(second)
	if len(result.Errors) == 0 {
		return nil
	}
	if now, _ := latest.file(watched); !bytes.Equal(now, served) {
		t.Error("a refused build replaced what the server serves")
	}
	texts := make([]string, 0, len(result.Errors))
	for _, m := range result.Errors {
		texts = append(texts, m.Text)
	}
	return errors.New(strings.Join(texts, "; "))
}

// readyBuild is the state of the development server once its first build has finished
func readyBuild() *built {
	b := newBuilt()
	b.take(map[string][]byte{"remark.mjs": []byte("built bundle"), "both.html": []byte("from the build")}, false)
	return b
}

func TestDevHandlerWaitsForTheFirstBuild(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		latest := newBuilt()
		handler := devHandler(latest, t.TempDir(), &url.URL{Scheme: "http", Host: "127.0.0.1:1"})
		rec := httptest.NewRecorder()
		answered := make(chan struct{})
		go func() {
			defer close(answered)
			handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/web/remark.mjs", http.NoBody))
		}()

		synctest.Wait()
		select {
		case <-answered:
			t.Fatalf("answered %d %q before any build had finished", rec.Code, rec.Body)
		default:
		}

		latest.take(map[string][]byte{"remark.mjs": []byte("built bundle")}, false)
		<-answered
		if rec.Code != http.StatusOK || rec.Body.String() != "built bundle" {
			t.Errorf("answered %d %q once the build was there", rec.Code, rec.Body)
		}
	})
}

func TestDevHandler(t *testing.T) {
	var seenHost, seenPath string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenHost, seenPath = r.Host, r.URL.RequestURI()
		_, _ = io.WriteString(w, "from the backend")
	}))
	defer backend.Close()
	backendURL, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatal(err)
	}

	assets := t.TempDir()
	for name, content := range map[string]string{"both.html": "from the assets", "index.html": "demo page", "iframe.html": "widget document"} {
		if err := os.WriteFile(filepath.Join(assets, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	srv := httptest.NewServer(devHandler(readyBuild(), assets, backendURL))
	defer srv.Close()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()

	get := func(t *testing.T, path string) (int, string, http.Header) {
		t.Helper()
		resp, err := client.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close() //nolint:errcheck // test
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(body), resp.Header
	}

	tests := []struct {
		name, path string
		code       int
		body       string
	}{
		{"the build is served under /web/", "/web/remark.mjs", http.StatusOK, "built bundle"},
		{"a name in both comes from the build", "/web/both.html", http.StatusOK, "from the build"},
		{"a name the build lacks comes from the assets", "/web/iframe.html", http.StatusOK, "widget document"},
		{"the directory answers with the demo page", "/web/", http.StatusOK, "demo page"},
		{"a missing name is not found", "/web/missing.html", http.StatusNotFound, "404 page not found\n"},
		{"the api goes to the backend", "/api/v1/config?site=remark", http.StatusOK, "from the backend"},
		{"auth goes to the backend", "/auth/status", http.StatusOK, "from the backend"},
		{"anything else is not found", "/other", http.StatusNotFound, "404 page not found\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, body, _ := get(t, tt.path)
			if code != tt.code || body != tt.body {
				t.Errorf("GET %s = %d %q, want %d %q", tt.path, code, body, tt.code, tt.body)
			}
		})
	}

	t.Run("a path cannot climb out of the served directories", func(t *testing.T) {
		if err := os.WriteFile(filepath.Join(filepath.Dir(assets), "outside.txt"), []byte("outside the assets"), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{"/web/../outside.txt", "/web/%2e%2e/outside.txt", "/web/..%2foutside.txt"} {
			if code, body, _ := get(t, path); code == http.StatusOK || strings.Contains(body, "outside the assets") {
				t.Errorf("GET %s = %d %q", path, code, body)
			}
		}
	})

	t.Run("the backend is asked under its own name, with the path and query intact", func(t *testing.T) {
		get(t, "/api/v1/find?site=remark&url=x")
		if seenHost != backendURL.Host || seenPath != "/api/v1/find?site=remark&url=x" {
			t.Errorf("the backend saw host %q and %q, want %q and the request as sent", seenHost, seenPath, backendURL.Host)
		}
	})

	t.Run("the root leads to the demo page", func(t *testing.T) {
		code, _, header := get(t, "/")
		if code != http.StatusFound || header.Get("Location") != "/web/" {
			t.Errorf("GET / = %d to %q, want a redirect to /web/", code, header.Get("Location"))
		}
	})

	t.Run("a widget file can be read from another origin and is revalidated", func(t *testing.T) {
		_, _, header := get(t, "/web/remark.mjs")
		if header.Get("Access-Control-Allow-Origin") != "*" || header.Get("Cache-Control") != "no-cache" {
			t.Errorf("headers %v", header)
		}
	})

}

func TestDevHandlerRebuilds(t *testing.T) {
	assets := t.TempDir()
	if err := os.WriteFile(filepath.Join(assets, "both.html"), []byte("from the assets"), 0o600); err != nil {
		t.Fatal(err)
	}
	latest := readyBuild()
	srv := httptest.NewServer(devHandler(latest, assets, &url.URL{Scheme: "http", Host: "127.0.0.1:1"}))
	defer srv.Close()
	client := &http.Client{}
	defer client.CloseIdleConnections()

	get := func(t *testing.T, path string) (int, string) {
		t.Helper()
		resp, err := client.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close() //nolint:errcheck // test
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(body)
	}

	t.Run("a reload is never told a built file has not changed", func(t *testing.T) {
		// two builds fit in one second, which is as fine as a modification time gets
		req, err := http.NewRequest(http.MethodGet, srv.URL+"/web/remark.mjs", http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("If-Modified-Since", time.Now().Add(time.Hour).UTC().Format(http.TimeFormat))
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close() //nolint:errcheck // test
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Last-Modified") != "" {
			t.Errorf("GET with If-Modified-Since = %d, Last-Modified %q", resp.StatusCode, resp.Header.Get("Last-Modified"))
		}
	})

	t.Run("a change that does not compile leaves the last build being served", func(t *testing.T) {
		latest.take(nil, true)
		if code, body := get(t, "/web/remark.mjs"); code != http.StatusOK || body != "built bundle" {
			t.Errorf("GET /web/remark.mjs = %d %q after a failed rebuild", code, body)
		}
	})

	t.Run("a rebuild replaces what is served", func(t *testing.T) {
		latest.take(map[string][]byte{"remark.mjs": []byte("rebuilt bundle")}, false)
		if _, body := get(t, "/web/remark.mjs"); body != "rebuilt bundle" {
			t.Errorf("GET /web/remark.mjs = %q after a rebuild", body)
		}
		if _, body := get(t, "/web/both.html"); body != "from the assets" {
			t.Errorf("GET /web/both.html = %q once the build no longer has it", body)
		}
	})
}
