// Command cleanupcheck fails if a script, workflow or test removes Docker resources with a filter that is
// wider than one Arcana installation. The label arcana.managed=true is on the resources of every Arcana on
// the host; only arcana.instance names one of them.
//
//	go run ./scripts/cleanupcheck [file...]   (default: every script, workflow and Go file in the repository)
//
// It reads text, not programs: a filter that a script assembles from parts is not found.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// listOnly marks a line that lists every installation in a file that also removes something.
const listOnly = "cleanup-check: list only"

var (
	// A filter, not the creation of a label (--label=arcana.managed=true).
	managed = regexp.MustCompile(`(^|[^-])label=arcana\.managed|"label",\s*"arcana\.managed`)
	// docker rm, docker volume rm, "docker", "rm" as arguments, and the Go client.
	removal  = regexp.MustCompile(`\bdocker\s+((container|volume|network)\s+)?(rm|remove)\b|["']rm["']|\b(Container|Volume|Network)Remove\(`)
	prune    = regexp.MustCompile(`\bdocker\s+(system|container|volume|network)\s+prune\b|["'](system|container|volume|network)["'],\s*["']prune["']|\b(Containers?|Volumes?|Networks?)Prune\(`)
	listing  = regexp.MustCompile(`\bdocker\s+(ps|(container|volume|network)\s+(ls|list))\b`)
	instance = regexp.MustCompile(`label=arcana\.instance=|"arcana\.instance=`)
)

func main() {
	files := os.Args[1:]
	if len(files) == 0 {
		var err error
		if files, err = repositoryFiles(); err != nil {
			fmt.Fprintln(os.Stderr, "cleanupcheck:", err)
			os.Exit(1)
		}
	}
	found := 0
	for _, name := range files {
		content, err := os.ReadFile(name) // #nosec G304 G703 -- files of this repository, or named by the developer.
		if os.IsNotExist(err) {
			continue // deleted, but not yet in a commit
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "cleanupcheck:", err)
			os.Exit(1)
		}
		for _, problem := range check(string(content)) {
			fmt.Printf("%s:%s\n", name, problem)
			found++
		}
	}
	if found > 0 {
		fmt.Printf("cleanupcheck: %d problem(s). Filter by label=arcana.instance=<installation ID>; see scripts/lib-cleanup.sh.\n", found)
		os.Exit(1)
	}
	fmt.Printf("cleanupcheck: %d files, nothing removes more than one installation\n", len(files))
}

func repositoryFiles() ([]string, error) {
	out, err := exec.Command("git", "ls-files", "-z", "--cached", "--others", "--exclude-standard").Output()
	if err != nil {
		return nil, fmt.Errorf("listing files: %w", err)
	}
	var files []string
	for _, name := range strings.Split(string(out), "\x00") {
		// The examples in the tests of this command are wrong on purpose.
		if !strings.HasPrefix(name, "scripts/cleanupcheck/") && scanned(name) {
			files = append(files, name)
		}
	}
	return files, nil
}

func scanned(name string) bool {
	switch filepath.Ext(name) {
	case ".sh", ".bash", ".py", ".js", ".mjs", ".ts", ".yml", ".yaml", ".mk", ".go":
		return true
	}
	return filepath.Base(name) == "Makefile"
}

// check returns the problems in one file, each as "line: message".
func check(content string) []string {
	var problems []string
	removes := false
	statements := split(content)
	for _, s := range statements {
		removes = removes || removal.MatchString(s.text) || prune.MatchString(s.text)
	}
	for _, s := range statements {
		if instance.MatchString(s.text) {
			continue
		}
		removesHere := removal.MatchString(s.text)
		problem := ""
		switch {
		case prune.MatchString(s.text):
			problem = "prunes the resources of every installation"
		case managed.MatchString(s.text) && removesHere:
			problem = "removes resources filtered only by arcana.managed"
		case managed.MatchString(s.text) && removes && !strings.Contains(s.text, listOnly):
			problem = "filters only by arcana.managed in a file that removes resources (if it only lists, end the line with \"" + listOnly + "\")"
		case listing.MatchString(s.text) && removesHere:
			problem = "removes what a listing without arcana.instance returns"
		}
		if problem != "" {
			problems = append(problems, fmt.Sprintf("%d: %s", s.line, problem))
		}
	}
	return problems
}

type statement struct {
	line int
	text string
}

// split joins lines that continue (a final \, |, && or ||) and drops comment lines.
func split(content string) []statement {
	var statements []statement
	open := false
	for i, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "//") {
			continue
		}
		if open {
			statements[len(statements)-1].text += " " + strings.TrimSuffix(trimmed, `\`)
		} else {
			statements = append(statements, statement{i + 1, strings.TrimSuffix(trimmed, `\`)})
		}
		open = strings.HasSuffix(trimmed, `\`) || strings.HasSuffix(trimmed, "|") || strings.HasSuffix(trimmed, "&&")
	}
	return statements
}
