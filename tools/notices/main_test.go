package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	mit = "Copyright (c) 2020 Someone\n\nPermission is hereby granted, free of charge, to any person, to deal in the Software without\nrestriction. The above copyright notice and this permission notice shall be included.\n"
	bsd = "Copyright 2009 Others\n\nRedistribution and use in source and binary forms, with or without modification, are permitted.\n" +
		"Neither the name of X may be used to endorse or promote products derived from this software.\n"
)

// tree writes files and returns a part whose linked packages are in dirs.
func tree(t *testing.T, name string, files map[string]string, dirs ...string) part {
	t.Helper()
	p := part{name: name, root: t.TempDir(), dirs: map[string]bool{}}
	for file, text := range files {
		file = filepath.Join(p.root, file)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range dirs {
		dir = filepath.Join(p.root, dir)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		p.dirs[dir] = true
	}
	return p
}

func TestNoticesCoverEverythingLinked(t *testing.T) {
	text, err := render("program", []part{
		tree(t, "a.example/one v1.0.0", map[string]string{"LICENSE": mit, "copied/code/LICENSE.txt": bsd, "unused/LICENSE": "secret terms", "license.go": "package one", "PATENTS": "a patent grant"},
			".", "copied/code/deep"),
		tree(t, "b.example/two v2.0.0", map[string]string{"COPYING": strings.ReplaceAll(mit, "\n", " \r\n"), "NOTICE": "credit where due"}, "inner"),
	})
	if err != nil {
		t.Fatal(err)
	}
	got := string(text)
	for _, want := range []string{"Software in program and its licenses", "- a.example/one v1.0.0: BSD-3-Clause, MIT\n", "- b.example/two v2.0.0: MIT\n",
		"MIT\n- a.example/one v1.0.0, LICENSE\n- b.example/two v2.0.0, COPYING\n", "BSD-3-Clause\n- a.example/one v1.0.0, copied/code/LICENSE.txt\n", "a patent grant", "credit where due"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	// Identical texts appear once, and folders that are not linked do not count.
	if strings.Count(got, "Copyright (c) 2020 Someone") != 1 || strings.Contains(got, "secret terms") || strings.Contains(got, "package one") {
		t.Errorf("%s", got)
	}
}

func TestUnclearLicensesStopTheBuild(t *testing.T) {
	for name, c := range map[string]struct {
		files map[string]string
		want  string
	}{
		"none":              {map[string]string{"README": "free, trust me"}, "has no license"},
		"only in a folder":  {map[string]string{"inner/LICENSE": mit}, "has no license"},
		"only a notice":     {map[string]string{"NOTICE": "hello"}, "has no license"},
		"unknown":           {map[string]string{"LICENSE": "All rights reserved."}, "not a license this tool knows"},
		"unknown in folder": {map[string]string{"LICENSE": mit, "inner/LICENSE": "GNU GENERAL PUBLIC LICENSE Version 3"}, "inner/LICENSE is not a license"},
		"one more unknown":  {map[string]string{"LICENSE": mit, "LICENSE-COMMERCIAL": "Pay first."}, "LICENSE-COMMERCIAL is not a license"},
	} {
		if text, err := render("program", []part{tree(t, "x.example/lib v1.0.0", c.files, "inner")}); err == nil || !strings.Contains(err.Error(), c.want) || text != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	p := tree(t, "x", map[string]string{"LICENSE": mit})
	p.dirs[filepath.Dir(p.root)] = true
	if _, err := collect(p); err == nil {
		t.Error("read outside its root")
	}
}

func TestBoringSSLIsAcceptedOnlyWhileUnused(t *testing.T) {
	const folder = "src/crypto/internal/boring"
	conditional := "The code in this directory\nare covered by the usual Go license.\n\nWhen building with GOEXPERIMENT=boringcrypto, the following applies.\n\nOther terms.\n"
	for name, c := range map[string]struct {
		part, text string
		dirs       []string
		accepted   bool
	}{
		"unused":            {"Go 1.0", conditional, []string{folder}, true},
		"linked":            {"Go 1.0", conditional, []string{folder, folder + "/syso"}, false},
		"terms changed":     {"Go 1.0", "Now all of it is under other terms.", []string{folder}, false},
		"in another module": {"x.example/lib v1", conditional, []string{folder}, false},
	} {
		text, err := render("program", []part{tree(t, c.part, map[string]string{"LICENSE": bsd, folder + "/LICENSE": c.text}, c.dirs...)})
		if (err == nil) != c.accepted || strings.Contains(string(text), "Other terms") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestCheckNoticesAChange(t *testing.T) {
	t.Chdir("../..")
	// This tool itself uses only Go, so it can be checked without a download.
	const dir = "tools/notices"
	parts, err := linked(dir, must(os.Getwd()))
	if err != nil || len(parts) != 2 || !strings.HasPrefix(parts[0].name, "Go 1.") || parts[1].name != "GoreeCloud Review" {
		t.Fatalf("%+v %v", parts, err)
	}
	text, err := render("notices", parts)
	if err != nil || !strings.Contains(string(text), "Apache-2.0\n- GoreeCloud Review, LICENSE\n") || !strings.Contains(string(text), "Google Inc.") && !strings.Contains(string(text), "Google LLC") {
		t.Fatalf("%v\n%s", err, text)
	}
	if err := run(dir, true); err == nil || !strings.Contains(err.Error(), "go run ./tools/notices tools/notices") {
		t.Fatalf("missing file accepted: %v", err)
	}
	file := filepath.Join(dir, fileName)
	t.Cleanup(func() { os.Remove(file) })
	if err := run(dir, false); err != nil {
		t.Fatal(err)
	}
	if err := run(dir, true); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, append(text, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run(dir, true); err == nil {
		t.Fatal("a changed file was accepted")
	}
}

func must(s string, err error) string {
	if err != nil {
		panic(err)
	}
	return s
}
