// Package manifest has chisel say which slices every path of a cut comes
// from. A slice of the tool's own, added to a copy of the package's file,
// generates chisel's manifest when it is cut alongside the slice asked
// about, and the manifest is then read with chisel's own reader. chisel does
// the work: nothing it knows is worked out again here.
package manifest

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/canonical/chisel/public/manifest"
	"github.com/klauspost/compress/zstd"
	"gopkg.in/yaml.v3"
)

// Slice is the slice Add gives a package, Dir where it has chisel write the
// manifest, and File the manifest itself. Every tool of the family uses
// these, named after the tool the trick came from.
const (
	Slice = "chisel-diff-manifest"
	Dir   = "/var/lib/chisel-diff"
	File  = Dir + "/manifest.wall"
)

// sliceDirs are where chisel reads package files from.
var sliceDirs = []string{"slices", "bin-slices"}

// Find is the file of pkg in the release at dir.
func Find(dir, pkg string) (string, error) {
	var found string
	for _, sub := range sliceDirs {
		root := filepath.Join(dir, sub)
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if p == root && errors.Is(err, fs.ErrNotExist) {
					return fs.SkipAll
				}
				return err
			}
			if !d.IsDir() && filepath.Base(p) == pkg+".yaml" {
				found = p
				return fs.SkipAll
			}
			return nil
		})
		if err != nil {
			return "", err
		}
		if found != "" {
			return found, nil
		}
	}
	return "", fmt.Errorf("package %s has no file in %s", pkg, dir)
}

// contents is what the slice holds, as yaml and as chisel reads it back.
const contents = "contents:\n  " + Dir + "/**: {generate: manifest}\n"

// Add gives pkg, in the release at dir, the slice that has chisel write its
// manifest. It is for a copy of a release: cut alongside a slice, it adds
// the manifest and the directories above it and nothing else. The file is
// rewritten from its yaml nodes, so anchors, aliases and comments stay. A
// package that has the slice already is left as it is, and one with a slice
// of that name holding anything else is an error.
func Add(dir, pkg string) error {
	p, err := Find(dir, pkg)
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("%s: %w", p, err)
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return fmt.Errorf("%s: not a mapping", p)
	}
	root := doc.Content[0]
	all := value(root, "slices")
	if all == nil {
		all = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "slices"}, all)
	}
	if all.Kind != yaml.MappingNode {
		return fmt.Errorf("%s: slices is not a mapping", p)
	}
	var slice yaml.Node
	if err := yaml.Unmarshal([]byte(contents), &slice); err != nil {
		return err
	}
	if has := value(all, Slice); has != nil {
		var got, want any
		if err := has.Decode(&got); err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		if err := slice.Decode(&want); err != nil {
			return err
		}
		if !reflect.DeepEqual(got, want) {
			return fmt.Errorf("%s: package %s has a slice %s of its own", p, pkg, Slice)
		}
		return nil
	}
	all.Content = append(all.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: Slice}, slice.Content[0])
	out, err := yaml.Marshal(&doc)
	if err != nil {
		return err
	}
	return os.WriteFile(p, out, 0644)
}

// value is the value of key in mapping m, aliases followed, or nil. Of two
// keys of one name the first counts.
func value(m *yaml.Node, key string) *yaml.Node {
	if m == nil {
		return nil
	}
	if m.Kind == yaml.AliasNode {
		m = m.Alias
	}
	if m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			v := m.Content[i+1]
			if v.Kind == yaml.AliasNode {
				v = v.Alias
			}
			return v
		}
	}
	return nil
}

// With is the slice to cut alongside one of pkg's, so that the cut has a
// manifest: <pkg>_<Slice>.
func With(pkg string) string {
	return pkg + "_" + Slice
}

// Origins reads the manifest of the rootfs at root, zstd-compressed as
// chisel writes it, for the slices each path comes from: the path, with no
// trailing slash, to its slices as <package>_<slice>. A directory chisel
// made only to hold others is not in it.
func Origins(root string) (map[string][]string, error) {
	p := filepath.Join(root, File)
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	dec, err := zstd.NewReader(f)
	if err != nil {
		return nil, err
	}
	defer dec.Close()
	m, err := manifest.Read(dec)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	out := map[string][]string{}
	err = m.IteratePaths("", func(mp *manifest.Path) error {
		out[strings.TrimSuffix(mp.Path, "/")] = mp.Slices
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	return out, nil
}

// Own is the paths of a rootfs that are there only because the slice was
// cut, for a listing to leave out: the manifest, and each directory above
// it up to the root that no slice delivered and nothing else is under.
// paths are the rootfs's, a directory with or without its trailing slash,
// and origins what Origins read. The result is keyed without the slash.
func Own(paths []string, origins map[string][]string) map[string]bool {
	own := map[string]bool{File: true}
	for dir := Dir; dir != ""; dir = dir[:strings.LastIndex(dir, "/")] {
		if _, ok := origins[dir]; ok {
			break
		}
		alone := true
		for _, p := range paths {
			p = strings.TrimSuffix(p, "/")
			if strings.HasPrefix(p, dir+"/") && !own[p] {
				alone = false
				break
			}
		}
		if !alone {
			break
		}
		own[dir] = true
	}
	return own
}
