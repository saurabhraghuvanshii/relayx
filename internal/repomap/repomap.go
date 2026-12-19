// Package repomap describes a repository's layout in a few lines, so an agent
// can skip listing the tree.
package repomap

import (
	"context"
	"fmt"
	"io/fs"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// maxFiles bounds the walk when the project is not a git repository.
const maxFiles = 20000

// skipDirs are never worth an agent's attention.
var skipDirs = map[string]bool{
	".git": true, ".relayx": true, "node_modules": true, "vendor": true, "dist": true, "build": true,
	"target": true, ".venv": true, "venv": true, "__pycache__": true, ".next": true, ".cache": true,
}

// keyFiles say what kind of project this is.
var keyFiles = map[string]bool{
	"readme.md": true, "agents.md": true, "claude.md": true, "makefile": true, "dockerfile": true,
	"go.mod": true, "package.json": true, "cargo.toml": true, "pyproject.toml": true, "requirements.txt": true,
	"pom.xml": true, "build.gradle": true, "gemfile": true, "composer.json": true, "tsconfig.json": true,
}

// Map returns the layout of the project at root: file count and kinds, the
// files at the top, and each top-level folder with its biggest subfolders.
func Map(root string) string {
	files := gitFiles(root)
	if files == nil {
		files = walk(root)
	}
	if len(files) == 0 {
		return "The project has no files yet."
	}

	exts := map[string]int{}
	var top []string
	dirs := map[string]int{}
	subs := map[string]map[string]int{}
	for _, f := range files {
		f = filepath.ToSlash(f)
		if strings.HasPrefix(f, ".relayx/") {
			continue
		}
		if e := strings.TrimPrefix(filepath.Ext(f), "."); e != "" {
			exts[strings.ToLower(e)]++
		}
		parts := strings.SplitN(f, "/", 3)
		if len(parts) == 1 {
			top = append(top, f)
			continue
		}
		dirs[parts[0]]++
		if len(parts) == 3 {
			if subs[parts[0]] == nil {
				subs[parts[0]] = map[string]int{}
			}
			subs[parts[0]][parts[1]]++
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "%d files", len(files))
	if kinds := ranked(exts, 6, ""); kinds != "" {
		fmt.Fprintf(&b, " (%s)", kinds)
	}
	b.WriteString("\n")
	if len(top) > 0 {
		sort.Slice(top, func(i, j int) bool {
			ki, kj := keyFiles[strings.ToLower(top[i])], keyFiles[strings.ToLower(top[j])]
			if ki != kj {
				return ki
			}
			return top[i] < top[j]
		})
		shown := top
		if len(shown) > 15 {
			shown = shown[:15]
		}
		fmt.Fprintf(&b, "./ %s", strings.Join(shown, " "))
		if extra := len(top) - len(shown); extra > 0 {
			fmt.Fprintf(&b, " +%d more", extra)
		}
		b.WriteString("\n")
	}
	names := make([]string, 0, len(dirs))
	for d := range dirs {
		names = append(names, d)
	}
	sort.Slice(names, func(i, j int) bool {
		if dirs[names[i]] != dirs[names[j]] {
			return dirs[names[i]] > dirs[names[j]]
		}
		return names[i] < names[j]
	})
	for i, d := range names {
		if i == 30 {
			fmt.Fprintf(&b, "+%d more folders\n", len(names)-30)
			break
		}
		fmt.Fprintf(&b, "%s/ %d", d, dirs[d])
		if s := ranked(subs[d], 8, "/"); s != "" {
			fmt.Fprintf(&b, ": %s", s)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// ranked is "a 40, b 5" for the n biggest counts.
func ranked(counts map[string]int, n int, suffix string) string {
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if counts[keys[i]] != counts[keys[j]] {
			return counts[keys[i]] > counts[keys[j]]
		}
		return keys[i] < keys[j]
	})
	var parts []string
	for i, k := range keys {
		if i == n {
			parts = append(parts, fmt.Sprintf("+%d more", len(keys)-n))
			break
		}
		parts = append(parts, fmt.Sprintf("%s%s %d", k, suffix, counts[k]))
	}
	return strings.Join(parts, ", ")
}

// gitFiles lists tracked and untracked-but-not-ignored files, or nil when
// root is not a git work tree.
func gitFiles(root string) []string {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", root, "ls-files", "--cached", "--others", "--exclude-standard").Output()
	if err != nil {
		return nil
	}
	var files []string
	for _, l := range strings.Split(string(out), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			files = append(files, l)
		}
	}
	if files == nil {
		files = []string{}
	}
	return files
}

func walk(root string) []string {
	var files []string
	filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if path != root && (skipDirs[d.Name()] || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if rel, err := filepath.Rel(root, path); err == nil {
			files = append(files, rel)
		}
		if len(files) >= maxFiles {
			return filepath.SkipAll
		}
		return nil
	})
	return files
}
