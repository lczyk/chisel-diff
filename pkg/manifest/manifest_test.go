package manifest

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"

	"github.com/canonical/chisel/public/jsonwall"
	"github.com/canonical/chisel/public/manifest"
	"github.com/klauspost/compress/zstd"
	"github.com/lczyk/assert"
	"gopkg.in/yaml.v3"
)

// release is a release dir holding files, by path under it.
func release(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	assert.NoError(t, os.WriteFile(filepath.Join(dir, "chisel.yaml"), []byte("format: v1\n"), 0644))
	for name, body := range files {
		p := filepath.Join(dir, name)
		assert.NoError(t, os.MkdirAll(filepath.Dir(p), 0755))
		assert.NoError(t, os.WriteFile(p, []byte(body), 0644))
	}
	return dir
}

// read is a package file as yaml: its slices' names in file order, and
// everything in it with aliases resolved.
func read(t *testing.T, path string) (names []string, all map[string]any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	assert.NoError(t, err)
	var doc yaml.Node
	assert.NoError(t, yaml.Unmarshal(raw, &doc))
	if ss := value(doc.Content[0], "slices"); ss != nil {
		for i := 0; i+1 < len(ss.Content); i += 2 {
			names = append(names, ss.Content[i].Value)
		}
	}
	assert.NoError(t, yaml.Unmarshal(raw, &all))
	return names, all
}

func TestFind(t *testing.T) {
	dir := release(t, map[string]string{
		"slices/demo.yaml":       "package: demo\n",
		"slices/sub/nested.yaml": "package: nested\n",
		"bin-slices/tool.yaml":   "package: tool\n",
		"slices/demo.yaml.orig":  "package: demo\n",
	})
	for pkg, want := range map[string]string{
		"demo":   "slices/demo.yaml",
		"nested": "slices/sub/nested.yaml",
		"tool":   "bin-slices/tool.yaml",
	} {
		got, err := Find(dir, pkg)
		assert.NoError(t, err)
		assert.Equal(t, got, filepath.Join(dir, want))
	}
	_, err := Find(dir, "ghost")
	assert.Error(t, err, "package ghost has no file")

	// A release with no bin-slices, or no slices, is not an error of its own.
	_, err = Find(release(t, nil), "demo")
	assert.Error(t, err, "package demo has no file")
}

func TestAdd(t *testing.T) {
	dir := release(t, map[string]string{
		"slices/demo.yaml": `package: demo
# a comment
common: &opts {arch: [amd64]}
essential:
  - demo_copyright
slices:
  bins:
    contents:
      /usr/bin/demo: *opts
  copyright:
    contents:
      /usr/share/doc/demo/copyright:
`,
		"slices/bare.yaml": "package: bare\n",
	})
	demo := filepath.Join(dir, "slices", "demo.yaml")
	_, before := read(t, demo)
	assert.NoError(t, Add(dir, "demo"))
	raw, err := os.ReadFile(demo)
	assert.NoError(t, err)
	assert.ContainsString(t, string(raw), "# a comment")
	assert.ContainsString(t, string(raw), "&opts")
	// The slices that were there are as they were, and the new one is last.
	names, after := read(t, demo)
	assert.EqualArrays(t, names, []string{"bins", "copyright", Slice})
	slices := after["slices"].(map[string]any)
	assert.That(t, reflect.DeepEqual(slices[Slice],
		map[string]any{"contents": map[string]any{Dir + "/**": map[string]any{"generate": "manifest"}}}))
	delete(slices, Slice)
	assert.That(t, reflect.DeepEqual(after, before))

	// Twice is once.
	assert.NoError(t, Add(dir, "demo"))
	again, err := os.ReadFile(demo)
	assert.NoError(t, err)
	assert.Equal(t, string(again), string(raw))

	// A file with no slices gets them.
	assert.NoError(t, Add(dir, "bare"))
	names, _ = read(t, filepath.Join(dir, "slices", "bare.yaml"))
	assert.EqualArrays(t, names, []string{Slice})

	// Slices that are an alias of a mapping get the slice there.
	al := release(t, map[string]string{"slices/al.yaml": "package: al\ndefs: &defs\n  bins:\n    contents:\n      /x:\nslices: *defs\n"})
	assert.NoError(t, Add(al, "al"))
	names, _ = read(t, filepath.Join(al, "slices", "al.yaml"))
	assert.EqualArrays(t, names, []string{"bins", Slice})

	assert.Error(t, Add(dir, "ghost"), "package ghost has no file")
}

func TestAddRefusesWhatItCannotUse(t *testing.T) {
	dir := release(t, map[string]string{
		"slices/taken.yaml": "package: taken\nslices:\n  " + Slice + ":\n    contents:\n      /usr/bin/taken:\n",
		"slices/list.yaml":  "package: list\nslices: [a, b]\n",
		"slices/text.yaml":  "just text\n",
		"slices/bad.yaml":   "package: bad\n  slices: [\n",
	})
	// A slice of the name that is not the one Add writes would be cut in
	// its place, and give no manifest where Origins looks.
	before, err := os.ReadFile(filepath.Join(dir, "slices", "taken.yaml"))
	assert.NoError(t, err)
	assert.Error(t, Add(dir, "taken"), "package taken has a slice "+Slice+" of its own")
	after, err := os.ReadFile(filepath.Join(dir, "slices", "taken.yaml"))
	assert.NoError(t, err)
	assert.Equal(t, string(after), string(before))

	assert.Error(t, Add(dir, "list"), "slices is not a mapping")
	assert.Error(t, Add(dir, "text"), "not a mapping")
	// A yaml error names the file.
	assert.Error(t, Add(dir, "bad"), filepath.Join("slices", "bad.yaml"))
}

func TestWith(t *testing.T) {
	assert.Equal(t, With("bash"), "bash_chisel-diff-manifest")
	assert.Equal(t, File, "/var/lib/chisel-diff/manifest.wall")
}

// wall writes rows under a fresh root as chisel writes a manifest there, a
// zstd jsonwall of schema, and returns the root.
func wall(t *testing.T, schema string, rows ...any) string {
	t.Helper()
	w := jsonwall.NewDBWriter(&jsonwall.DBWriterOptions{Schema: schema})
	for _, r := range rows {
		assert.NoError(t, w.Add(r))
	}
	root := t.TempDir()
	path := filepath.Join(root, File)
	assert.NoError(t, os.MkdirAll(filepath.Dir(path), 0755))
	f, err := os.Create(path)
	assert.NoError(t, err)
	enc, err := zstd.NewWriter(f)
	assert.NoError(t, err)
	_, err = w.WriteTo(enc)
	assert.NoError(t, err)
	assert.NoError(t, enc.Close())
	assert.NoError(t, f.Close())
	return root
}

func TestOrigins(t *testing.T) {
	root := wall(t, manifest.Schema,
		&manifest.Content{Kind: "content", Slice: "libc6_libs", Path: "/usr/lib/x86_64-linux-gnu/libc.so.6"},
		&manifest.Package{Kind: "package", Name: "libc6", Version: "2.39", Digest: "ff", Arch: "amd64"},
		&manifest.Path{Kind: "path", Path: "/usr/lib/", Mode: "0755", Slices: []string{"base-files_lib"}},
		&manifest.Path{Kind: "path", Path: "/usr/lib/x86_64-linux-gnu/libc.so.6", Mode: "0755", Slices: []string{"libc6_libs"}},
		&manifest.Path{Kind: "path", Path: "/etc/shared", Mode: "0644", Slices: []string{"a_one", "b_two"}},
		&manifest.Slice{Kind: "slice", Name: "libc6_libs"},
	)
	got, err := Origins(root)
	assert.NoError(t, err)
	assert.That(t, reflect.DeepEqual(got, map[string][]string{
		"/usr/lib":                            {"base-files_lib"},
		"/usr/lib/x86_64-linux-gnu/libc.so.6": {"libc6_libs"},
		"/etc/shared":                         {"a_one", "b_two"},
	}), got)

	// A schema chisel's reader does not know is an error, not a guess.
	_, err = Origins(wall(t, "9.9", &manifest.Path{Kind: "path", Path: "/x", Slices: []string{"a_b"}}))
	assert.Error(t, err, `unknown schema version "9.9"`)

	// A rootfs with no manifest: the slice was not cut alongside.
	_, err = Origins(t.TempDir())
	assert.ErrorIs(t, err, os.ErrNotExist)
}

func TestOwn(t *testing.T) {
	own := func(paths []string, origins map[string][]string) []string {
		var out []string
		for p := range Own(paths, origins) {
			out = append(out, p)
		}
		sort.Strings(out)
		return out
	}
	paths := []string{"/usr", "/usr/bin", "/var", "/var/lib", Dir, File}
	// Nothing else under /var: the whole chain is the slice's own.
	assert.EqualArrays(t, own(paths, nil), []string{"/var", "/var/lib", Dir, File})

	// Something else under /var/lib keeps it and /var.
	assert.EqualArrays(t, own(append([]string{"/var/lib/dpkg"}, paths...), nil), []string{Dir, File})

	// A directory a slice delivered stays, and so does what is above it.
	assert.EqualArrays(t, own(paths, map[string][]string{"/var/lib": {"base-files_var"}}), []string{Dir, File})

	// Directories listed with their trailing slash are the same paths.
	slashed := []string{"/usr/", "/usr/bin/", "/var/", "/var/lib/", Dir + "/", File}
	assert.EqualArrays(t, own(slashed, nil), []string{"/var", "/var/lib", Dir, File})
	assert.EqualArrays(t, own(append([]string{"/var/lib/dpkg/"}, slashed...), nil), []string{Dir, File})

	// The manifest is the slice's own whatever else there is.
	assert.EqualArrays(t, own(nil, map[string][]string{Dir: {"x_y"}}), []string{File})
}
