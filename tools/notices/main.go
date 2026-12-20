// Command notices writes THIRD-PARTY-NOTICES.md: the licence text of every
// module that is compiled into loc, on every platform the project claims.
//
// A program built from this repository contains other people's code, and their
// licences ask that the notices travel with every copy of that program. The
// file is generated, so it cannot drift from the code by hand.
//
//	go run ./tools/notices          write the file
//	go run ./tools/notices -check   fail if the file is not what would be written
//
// Module versions are left out on purpose. An upgrade that leaves the licences
// alone then changes nothing here, and one that changes a licence, or adds or
// removes a module, fails the check.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

const (
	outFile = "THIRD-PARTY-NOTICES.md"
	target  = "./cmd/loc"
	stdlib  = "The Go standard library and runtime"
)

// The platforms CI compiles for. A module can be linked on one of them only:
// go-tpm is linked on Windows alone.
var platforms = []string{"darwin", "linux", "windows"}

var arches = []string{"amd64", "arm64"}

var licenceFile = regexp.MustCompile(`(?i)^(licen[cs]e|copying|notice)([-.].*)?$`)

// notice is one licence file, and who it covers.
type notice struct {
	owner string // a module, or a module and the folder inside it
	text  string
}

func main() {
	check := flag.Bool("check", false, "fail if "+outFile+" is out of date, and write nothing")
	flag.Parse()
	if err := run(*check, outFile, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "notices:", err)
		os.Exit(1)
	}
}

func run(check bool, path string, out io.Writer) error {
	found, err := collect()
	if err != nil {
		return err
	}
	want, err := render(found)
	if err != nil {
		return err
	}
	if !check {
		return os.WriteFile(path, want, 0o644)
	}
	if err := compare(path, want); err != nil {
		return err
	}
	fmt.Fprintf(out, "notices: %s is up to date (%d notices)\n", path, len(found))
	return nil
}

func compare(path string, want []byte) error {
	got, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	// A checkout on Windows may hold CRLF line endings.
	if bytes.Equal(bytes.ReplaceAll(got, []byte("\r\n"), []byte("\n")), want) {
		return nil
	}
	return fmt.Errorf("%s is out of date; run `make notices` and commit the result", path)
}

// collect finds the licence files of everything linked into loc. For each
// linked package it reads the package's own folder and every folder above it
// up to the module's root, because a module may carry code copied from
// elsewhere under that code's own licence.
func collect() ([]notice, error) {
	files := map[string]string{} // licence file -> owner
	inSource := map[string]notice{}
	for _, goos := range platforms {
		for _, arch := range arches {
			pkgs, err := linked(goos, arch)
			if err != nil {
				return nil, err
			}
			for _, p := range pkgs {
				// goLicence reads the standard library's licence file.
				if p.module != stdlib {
					if err := licencesOf(p, files); err != nil {
						return nil, err
					}
				}
				if err := licencesInSource(p, inSource); err != nil {
					return nil, err
				}
			}
		}
	}
	found := make([]notice, 0, len(files)+1)
	for file, owner := range files {
		text, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		found = append(found, notice{owner, string(text)})
	}
	for _, n := range inSource {
		found = append(found, n)
	}
	text, err := goLicence()
	if err != nil {
		return nil, err
	}
	return append(found, notice{stdlib, text}), nil
}

// pkg is one linked package that comes from another module or from the
// standard library, whose root is GOROOT.
type pkg struct {
	module, root, dir string
	sources           []string
}

func linked(goos, arch string) ([]pkg, error) {
	const (
		sources = `{{"\t"}}{{$.Dir}}{{range $.GoFiles}}{{"\t"}}{{.}}{{end}}{{range $.SFiles}}{{"\t"}}{{.}}{{end}}`
		format  = `{{if .Standard}}` + stdlib + `{{"\t"}}{{.Root}}` + sources +
			`{{else}}{{with .Module}}{{if not .Main}}{{.Path}}{{"\t"}}{{.Dir}}` + sources + `{{end}}{{end}}{{end}}`
	)
	cmd := exec.Command("go", "list", "-deps", "-f", format, target)
	cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+arch, "CGO_ENABLED=0")
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list for %s/%s: %w", goos, arch, err)
	}
	var pkgs []pkg
	modules := 0
	for _, line := range strings.Split(string(out), "\n") {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) < 3 || f[1] == "" || f[2] == "" {
			return nil, fmt.Errorf("go list for %s/%s: cannot read %q", goos, arch, line)
		}
		pkgs = append(pkgs, pkg{f[0], f[1], f[2], f[3:]})
		if f[0] != stdlib {
			modules++
		}
	}
	if modules == 0 {
		return nil, fmt.Errorf("go list for %s/%s named no other module", goos, arch)
	}
	return pkgs, nil
}

func licencesOf(p pkg, files map[string]string) error {
	for dir := p.dir; ; dir = filepath.Dir(dir) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		atRoot, any := dir == p.root, false
		for _, e := range entries {
			if e.IsDir() || !licenceFile.MatchString(e.Name()) || filepath.Ext(e.Name()) == ".go" {
				continue
			}
			any = true
			owner := p.module
			if !atRoot {
				rel, err := filepath.Rel(p.root, dir)
				if err != nil {
					return err
				}
				owner += " (" + filepath.ToSlash(rel) + ")"
			}
			files[filepath.Join(dir, e.Name())] = owner
		}
		if atRoot {
			if !any {
				return fmt.Errorf("%s has no licence file at its root", p.module)
			}
			return nil
		}
		if len(dir) <= len(p.root) {
			return fmt.Errorf("%s is not inside its module %s", p.dir, p.root)
		}
	}
}

// grant is the first line of the terms of an MIT or a BSD licence.
var grant = regexp.MustCompile(`Permission is hereby granted, free of charge|Redistribution and use in source and binary forms`)

// licencesInSource finds licences that are written out in a comment at the top
// of a source file, which is where copied code often carries its own. A file
// that only names a licence, without its text, is not found.
func licencesInSource(p pkg, found map[string]notice) error {
	for _, name := range p.sources {
		path := filepath.Join(p.dir, name)
		text, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		head := topComment(string(text))
		if !grant.MatchString(strings.Join(strings.Fields(head), " ")) {
			continue
		}
		rel, err := filepath.Rel(p.root, path)
		if err != nil {
			return err
		}
		found[path] = notice{p.module + " (" + filepath.ToSlash(rel) + ")", head}
	}
	return nil
}

// topComment returns the comments above a file's first line of code, without
// their markers.
func topComment(src string) string {
	var out []string
	block := false
	for _, line := range strings.Split(src, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case block:
			body, _, end := strings.Cut(line, "*/")
			block = !end
			out = append(out, strings.TrimPrefix(strings.TrimPrefix(body, "*"), " "))
		case strings.HasPrefix(line, "/*"):
			body, _, end := strings.Cut(line[2:], "*/")
			block = !end
			out = append(out, strings.TrimSpace(body))
		case strings.HasPrefix(line, "//go:"): // an instruction to the compiler
		case strings.HasPrefix(line, "//"):
			out = append(out, strings.TrimPrefix(line[2:], " "))
		case line == "":
			out = append(out, "")
		default:
			return strings.Join(out, "\n")
		}
	}
	return strings.Join(out, "\n")
}

// goLicence reads the toolchain's own licence, since the standard library and
// the runtime are linked in too. Homebrew keeps it one folder above GOROOT.
func goLicence() (string, error) {
	out, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		return "", fmt.Errorf("go env GOROOT: %w", err)
	}
	root := strings.TrimSpace(string(out))
	for _, dir := range []string{root, filepath.Dir(root)} {
		text, err := os.ReadFile(filepath.Join(dir, "LICENSE"))
		if err == nil {
			return string(text), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	return "", fmt.Errorf("no LICENSE in %s or the folder above it", root)
}

// kinds names the licences whose terms a text contains. An unknown text is an
// error: a person has to read a new kind of licence before it ships.
func kinds(text string) (string, error) {
	flat := strings.Join(strings.Fields(text), " ")
	var names []string
	if strings.Contains(flat, "TERMS AND CONDITIONS FOR USE, REPRODUCTION, AND DISTRIBUTION") {
		names = append(names, "Apache 2.0")
	}
	if strings.Contains(flat, "Permission is hereby granted, free of charge") {
		names = append(names, "MIT")
	}
	if strings.Contains(flat, "Redistribution and use in source and binary forms") {
		names = append(names, "BSD")
	}
	if len(names) == 0 {
		return "", errors.New("a licence this tool does not know; read it, then teach kinds its name")
	}
	return strings.Join(names, ", "), nil
}

// render lists every owner with its licence, then prints each distinct text
// once. Texts that differ only in white space count as one.
func render(found []notice) ([]byte, error) {
	sort.Slice(found, func(i, j int) bool {
		if found[i].owner != found[j].owner {
			return found[i].owner < found[j].owner
		}
		return found[i].text < found[j].text
	})
	var texts []string
	number := map[string]int{}
	owners := map[int][]string{}
	var b bytes.Buffer
	b.WriteString("# Third-party notices\n\n" +
		"<!-- Generated by tools/notices. Do not edit: run `make notices`. -->\n\n" +
		"A built `loc` contains code from the projects below. Their licences ask that these\n" +
		"notices go with every copy of the program. Some are linked on one platform only.\n\n" +
		"| Project | Licence | Text |\n|---|---|---|\n")
	for _, n := range found {
		kind, err := kinds(n.text)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", n.owner, err)
		}
		key := strings.Join(strings.Fields(n.text), " ")
		id, seen := number[key]
		if !seen {
			texts = append(texts, n.text)
			id = len(texts)
			number[key] = id
		}
		owners[id] = append(owners[id], n.owner)
		fmt.Fprintf(&b, "| %s | %s | [%d](#text-%d) |\n", n.owner, kind, id, id)
	}
	for i, text := range texts {
		fmt.Fprintf(&b, "\n## Text %d\n\nFor: %s.\n\n````text\n%s\n````\n",
			i+1, strings.Join(owners[i+1], ", "), clean(text))
	}
	return b.Bytes(), nil
}

// clean drops line-end white space and blank lines at either end. It changes
// no word.
func clean(text string) string {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " \t\f")
	}
	return strings.Trim(strings.Join(lines, "\n"), "\n")
}
