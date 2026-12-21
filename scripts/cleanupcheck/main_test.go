package main

import (
	"strings"
	"testing"
)

func TestCheck_FindsCleanupsWiderThanOneInstallation(t *testing.T) {
	for name, test := range map[string]struct {
		content string
		lines   string // of the problems, in order
	}{
		"the cleanup of scripts/kind-helm-e2e.sh in v0.4.0": {`cleanup() {
  docker ps -aq --filter label=arcana.managed=true | xargs -r docker rm -f >/dev/null 2>&1 || true
  docker volume ls -q --filter label=arcana.managed=true | xargs -r docker volume rm -f >/dev/null 2>&1 || true
  docker network ls -q --filter label=arcana.managed=true | xargs -r docker network rm >/dev/null 2>&1 || true
}`, "2 3 4"},
		"through a variable":      {"ids=$(docker ps -aq --filter label=arcana.managed=true)\ndocker rm -f $ids", "1"},
		"over several lines":      {"docker volume ls -q \\\n  --filter label=arcana.managed=true |\n  xargs docker volume rm", "1"},
		"in a workflow":           {"      - run: docker rm -f $(docker ps -aq --filter label=arcana.managed)", "1"},
		"everything":              {"docker rm -f $(docker ps -aq)", "1"},
		"prune":                   {"docker system prune -f\ndocker volume prune --filter label=arcana.managed=true", "1 2"},
		"prune, as arguments":     {`docker(t, ctx, "volume", "prune", "-f")`, "1"},
		"arguments":               {`for _, k := range [][]string{{"ps", "-aq", "--filter", "label=arcana.managed=true"}, {"rm", "-f"}} {`, "1"},
		"the Go client":           {"f := make(client.Filters).Add(\"label\", \"arcana.managed=true\")\nc.VolumeRemove(ctx, id)", "1"},
		"the mark does not help":  {"docker ps -q --filter label=arcana.managed=true | xargs docker rm # " + listOnly, "1"},
		"one installation":        {`docker ps -aq --filter "label=arcana.instance=$id" | xargs -r docker rm -f`, ""},
		"both labels":             {`docker rm -f $(docker ps -aq --filter label=arcana.managed=true --filter "label=arcana.instance=$id")`, ""},
		"one container by name":   {`docker rm -f "$name"`, ""},
		"a list, marked":          {"docker ps --filter label=arcana.managed=true # " + listOnly + "\ndocker rm \"$own\"", ""},
		"a list, nothing removed": {"docker ps --filter label=arcana.managed=true", ""},
		"a label that is created": {"docker volume create --label=arcana.managed=true v\ndocker volume rm v", ""},
		"a comment":               {"# never: docker ps -q --filter label=arcana.managed=true | xargs docker rm", ""},
	} {
		t.Run(name, func(t *testing.T) {
			var lines []string
			for _, problem := range check(test.content) {
				lines = append(lines, problem[:strings.Index(problem, ":")])
			}
			if got := strings.Join(lines, " "); got != test.lines {
				t.Errorf("problems on lines %q, want %q: %v", got, test.lines, check(test.content))
			}
		})
	}
}
