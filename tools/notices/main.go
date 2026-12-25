// Command notices collects the license notices of everything that is linked into
// a program, so that the program can carry them wherever it is copied.
//
// Run it from the repository root after changing a dependency or Go itself:
//
//	go run ./tools/notices cmd/gc-review-server          writes NOTICES.txt there
//	go run ./tools/notices -check cmd/gc-review-server   fails if it is out of date
//
// It stops at a license it does not know. A person must then check the terms
// before the library is used.
package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const (
	fileName = "NOTICES.txt"
	own      = "github.com/GoreeCloud/review"
)

func main() {
	check := flag.Bool("check", false, "compare instead of writing")
	flag.Parse()
	if flag.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: go run ./tools/notices [-check] DIR")
		os.Exit(2)
	}
	if err := run(flag.Arg(0), *check); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(dir string, check bool) error {
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	parts, err := linked(dir, root)
	if err != nil {
		return err
	}
	text, err := render(filepath.Base(dir), parts)
	if err != nil {
		return err
	}
	file := filepath.Join(dir, fileName)
	if !check {
		return os.WriteFile(file, text, 0o644)
	}
	if current, err := os.ReadFile(file); err != nil || !bytes.Equal(current, text) {
		return errors.Join(err, fmt.Errorf("%s does not match what is linked into the program; run: go run ./tools/notices %s", file, filepath.ToSlash(dir)))
	}
	return nil
}

// part is something with its own license: a module, Go itself or this project.
type part struct {
	name string
	root string
	// dirs hold the packages that are linked in. A folder inside a module can
	// have its own license, for example for copied code.
	dirs map[string]bool
}

func command(dir string, args ...string) ([]byte, error) {
	c := exec.Command("go", args...)
	c.Dir = dir
	// The released program is built like this, wherever the check runs.
	c.Env = append(os.Environ(), "GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0", "GOEXPERIMENT=", "GOFLAGS=-mod=readonly")
	c.Stderr = os.Stderr
	out, err := c.Output()
	if err != nil {
		return nil, fmt.Errorf("go %s: %w", args[0], err)
	}
	return out, nil
}

// linked asks Go which packages the program in dir contains.
func linked(dir, root string) ([]part, error) {
	raw, err := command(dir, "env", "-json", "GOROOT", "GOVERSION")
	if err != nil {
		return nil, err
	}
	var env struct{ GOROOT, GOVERSION string }
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, err
	}
	if raw, err = command(dir, "list", "-deps", "-json=Dir,Standard,Module", "."); err != nil {
		return nil, err
	}
	parts := map[string]*part{}
	add := func(name, root, dir string) {
		if parts[name] == nil {
			parts[name] = &part{name, root, map[string]bool{}}
		}
		parts[name].dirs[dir] = true
	}
	for d := json.NewDecoder(bytes.NewReader(raw)); ; {
		var p struct {
			Dir      string
			Standard bool
			Module   *struct{ Path, Version, Dir string }
		}
		if err := d.Decode(&p); err == io.EOF {
			break
		} else if err != nil {
			return nil, err
		}
		switch {
		case p.Standard && p.Dir == "": // unsafe and similar have no source
		case p.Standard:
			add("Go "+strings.TrimPrefix(env.GOVERSION, "go"), env.GOROOT, p.Dir)
		case p.Module == nil || p.Dir == "" || p.Module.Dir == "":
			return nil, errors.New("a package does not belong to any module")
		case p.Module.Path == own || strings.HasPrefix(p.Module.Path, own+"/"):
			add("GoreeCloud Review", root, p.Dir)
		default:
			add(p.Module.Path+" "+p.Module.Version, p.Module.Dir, p.Dir)
		}
	}
	list := []part{}
	for _, name := range slices.Sorted(maps.Keys(parts)) {
		list = append(list, *parts[name])
	}
	return list, nil
}

var (
	licenseFile = regexp.MustCompile(`(?i)^(licen[cs]e|copying|unlicense)([-.].*)?$`)
	noticeFile  = regexp.MustCompile(`(?i)^(notice|patents|copyright)([-.].*)?$`)
)

// notice is one distinct text and everything it applies to.
type notice struct {
	text  string
	kind  string
	names []string
}

// collect reads the notices from each linked folder up to the root of its part.
func collect(p part) ([]notice, error) {
	seen := map[string]bool{}
	var out []notice
	licensed := false
	for _, dir := range slices.Sorted(maps.Keys(p.dirs)) {
		relative, err := filepath.Rel(p.root, dir)
		if err != nil || !filepath.IsLocal(relative) {
			return nil, fmt.Errorf("%s: %s is outside its root", p.name, dir)
		}
		for relative = filepath.ToSlash(relative); ; relative = path.Dir(relative) {
			if !seen[relative] {
				seen[relative] = true
				entries, err := os.ReadDir(filepath.Join(p.root, filepath.FromSlash(relative)))
				if err != nil {
					return nil, err
				}
				for _, e := range entries {
					isLicense := licenseFile.MatchString(e.Name())
					if strings.HasSuffix(e.Name(), ".go") || !e.Type().IsRegular() || !isLicense && !noticeFile.MatchString(e.Name()) {
						continue
					}
					raw, err := os.ReadFile(filepath.Join(p.root, filepath.FromSlash(relative), e.Name()))
					if err != nil {
						return nil, err
					}
					where := path.Join(relative, e.Name())
					n := notice{text: clean(string(raw)), kind: "additional notice", names: []string{p.name + ", " + where}}
					if isLicense {
						if unusedBoringSSL(p, where, n.text) {
							continue
						}
						if n.kind = identify(n.text); n.kind == "" {
							return nil, fmt.Errorf("%s: %s is not a license this tool knows; check its terms before using the library", p.name, where)
						}
						licensed = licensed || relative == "."
					}
					out = append(out, n)
				}
			}
			if relative == "." {
				break
			}
		}
	}
	if !licensed {
		return nil, fmt.Errorf("%s has no license", p.name)
	}
	return out, nil
}

// unusedBoringSSL recognizes the one license in Go's own source that depends on
// how Go is used. It says that Go's license covers that folder, and that the
// BoringSSL license is added only for the object files in the folder syso, which
// an ordinary build does not link.
func unusedBoringSSL(p part, where, text string) bool {
	const folder = "src/crypto/internal/boring"
	return strings.HasPrefix(p.name, "Go ") && where == folder+"/LICENSE" && !p.dirs[filepath.Join(p.root, filepath.FromSlash(folder+"/syso"))] &&
		strings.Contains(text, "are covered by the usual Go license") &&
		strings.Contains(text, "When building with GOEXPERIMENT=boringcrypto, the following applies.")
}

// clean removes only invisible differences.
func clean(text string) string {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " \t\f")
	}
	return strings.Trim(strings.Join(lines, "\n"), "\n") + "\n"
}

// identify recognizes the licenses that Review has accepted, by their terms.
func identify(text string) string {
	words := strings.Join(strings.Fields(text), " ")
	has := func(phrases ...string) bool {
		return !slices.ContainsFunc(phrases, func(p string) bool { return !strings.Contains(words, p) })
	}
	switch {
	case has("Apache License Version 2.0, January 2004", "TERMS AND CONDITIONS FOR USE, REPRODUCTION, AND DISTRIBUTION", "Grant of Patent License", "Redistribution. You may reproduce"):
		return "Apache-2.0"
	case has("Permission is hereby granted, free of charge", "to deal in the Software without restriction", "The above copyright notice and this permission notice shall be included"):
		return "MIT"
	case has("Redistribution and use in source and binary forms, with or without modification, are permitted", "Neither the name", "endorse or promote products derived from this software"):
		return "BSD-3-Clause"
	}
	return ""
}

func render(program string, parts []part) ([]byte, error) {
	grouped := map[string]*notice{}
	var all []*notice
	var b strings.Builder
	fmt.Fprintf(&b, "Software in %s and its licenses\n\nMade by tools/notices from the exact versions below. Do not edit.\n\n", program)
	for _, p := range parts {
		found, err := collect(p)
		if err != nil {
			return nil, err
		}
		kinds := map[string]bool{}
		for _, n := range found {
			if n.kind != "additional notice" {
				kinds[n.kind] = true
			}
			if g := grouped[n.text]; g != nil {
				g.names = append(g.names, n.names...)
				continue
			}
			grouped[n.text] = &n
			all = append(all, &n)
		}
		fmt.Fprintf(&b, "- %s: %s\n", p.name, strings.Join(slices.Sorted(maps.Keys(kinds)), ", "))
	}
	slices.SortStableFunc(all, func(a, b *notice) int { return cmp.Compare(a.names[0], b.names[0]) })
	for _, n := range all {
		fmt.Fprintf(&b, "\n%s\n\n%s\n", strings.Repeat("=", 80), n.kind)
		for _, name := range n.names {
			fmt.Fprintf(&b, "- %s\n", name)
		}
		b.WriteString("\n" + n.text)
	}
	return []byte(b.String()), nil
}
