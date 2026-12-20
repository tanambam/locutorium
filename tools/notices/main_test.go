package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	mit = "MIT License\n\nCopyright (c) 2020 Alice\n\nPermission is hereby granted, free of charge, to any person\n"
	bsd = "Copyright (c) 2021 Bob\n\nRedistribution and use in source and binary forms\n"
)

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The committed file must match what the tool writes from go.mod. This runs
// the real thing, and then shows that the same check fails with one module gone.
func TestCommittedFileIsCurrent(t *testing.T) {
	t.Chdir("../..")
	if err := run(true, outFile, io.Discard); err != nil {
		t.Fatal(err)
	}
	text, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatal(err)
	}
	// go-tpm is linked on Windows only, and memmove's licence is inside the
	// standard library's source.
	for _, owner := range []string{"github.com/google/go-tpm", stdlib + " (src/runtime/memmove_amd64.s)"} {
		if !strings.Contains(string(text), "\n| "+owner+" |") {
			t.Errorf("no row for %s", owner)
		}
	}
	before, rest, ok := strings.Cut(string(text), "| github.com/google/go-tpm |")
	if !ok {
		t.Fatal("cannot take out the row for go-tpm")
	}
	_, after, _ := strings.Cut(rest, "\n")
	short := filepath.Join(t.TempDir(), outFile)
	write(t, short, before+after)
	err = run(true, short, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "out of date") {
		t.Fatalf("a missing module passed the check: %v", err)
	}
}

// Every module go.mod requires is either in the file or named here as not linked.
func TestEveryRequiredModuleIsNamed(t *testing.T) {
	t.Chdir("../..")
	mod, err := os.ReadFile("go.mod")
	if err != nil {
		t.Fatal(err)
	}
	text, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, line := range strings.Split(string(mod), "\n") {
		f := strings.Fields(line)
		if !strings.HasPrefix(line, "\t") || len(f) < 2 {
			continue
		}
		seen++
		if !strings.Contains(string(text), "| "+f[0]+" |") {
			t.Errorf("%s is in go.mod and not in %s", f[0], outFile)
		}
	}
	if seen == 0 {
		t.Fatal("read no module from go.mod")
	}
}

func TestLicencesOfReadsUpToTheModuleRoot(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "LICENSE"), mit)
	write(t, filepath.Join(root, "NOTICE.txt"), mit)
	write(t, filepath.Join(root, "license.go"), "package x\n")
	write(t, filepath.Join(root, "a", "b", "COPYING"), bsd)
	write(t, filepath.Join(root, "other", "LICENSE"), bsd)
	files := map[string]string{}
	p := pkg{"example.com/m", root, filepath.Join(root, "a", "b"), nil}
	if err := licencesOf(p, files); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		filepath.Join(root, "LICENSE"):           "example.com/m",
		filepath.Join(root, "NOTICE.txt"):        "example.com/m",
		filepath.Join(root, "a", "b", "COPYING"): "example.com/m (a/b)",
	}
	if len(files) != len(want) {
		t.Fatalf("got %v, want %v", files, want)
	}
	for f, owner := range want {
		if files[f] != owner {
			t.Errorf("%s: got %q, want %q", f, files[f], owner)
		}
	}
}

func TestAModuleWithNoLicenceIsRefused(t *testing.T) {
	root := t.TempDir()
	err := licencesOf(pkg{"example.com/m", root, root, nil}, map[string]string{})
	if err == nil || !strings.Contains(err.Error(), "no licence file") {
		t.Fatalf("got %v", err)
	}
}

func TestALicenceInsideASourceFileIsFound(t *testing.T) {
	root := t.TempDir()
	lines := "// " + strings.ReplaceAll(strings.TrimSpace(mit), "\n", "\n// ")
	write(t, filepath.Join(root, "a", "line.go"), "//go:build linux\n\n"+lines+"\n\npackage a\n\n// after the code\n")
	write(t, filepath.Join(root, "a", "block.go"), "/*\n * "+strings.ReplaceAll(strings.TrimSpace(bsd), "\n", "\n * ")+"\n */\npackage a\n")
	write(t, filepath.Join(root, "a", "plain.go"), "// Copyright Carol. See LICENSE.\npackage a\n")
	found := map[string]notice{}
	p := pkg{"example.com/m", root, filepath.Join(root, "a"), []string{"line.go", "block.go", "plain.go"}}
	if err := licencesInSource(p, found); err != nil {
		t.Fatal(err)
	}
	if len(found) != 2 {
		t.Fatalf("got %v, want two", found)
	}
	line := found[filepath.Join(root, "a", "line.go")]
	if line.owner != "example.com/m (a/line.go)" || clean(line.text) != strings.TrimSpace(mit) {
		t.Errorf("line comments: got %+v", line)
	}
	block := found[filepath.Join(root, "a", "block.go")]
	if clean(block.text) != strings.TrimSpace(bsd) {
		t.Errorf("block comment: got %q", block.text)
	}
}

func TestAnUnknownLicenceIsRefused(t *testing.T) {
	_, err := render([]notice{{"example.com/m", "All rights reserved."}})
	if err == nil || !strings.Contains(err.Error(), "example.com/m") {
		t.Fatalf("got %v", err)
	}
}

func TestRenderPrintsEachTextOnce(t *testing.T) {
	out, err := render([]notice{
		{"example.com/b", "  " + strings.ReplaceAll(mit, "\n", " \r\n")},
		{"example.com/c", bsd},
		{"example.com/a", mit},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := string(out)
	if n := strings.Count(got, "Copyright (c) 2020 Alice"); n != 1 {
		t.Errorf("the MIT text is printed %d times", n)
	}
	for _, want := range []string{
		"| example.com/a | MIT | [1](#text-1) |",
		"| example.com/b | MIT | [1](#text-1) |",
		"| example.com/c | BSD | [2](#text-2) |",
		"For: example.com/a, example.com/b.",
		"Copyright (c) 2021 Bob",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}
