// Package plan makes the dependency graph and the execution plan of `up`. It is pure: it makes no
// runtime calls, and the same project always gives the same plan (DESIGN.md §7).
package plan

import (
	"fmt"
	"io"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/danieldonoghue/container-compose/internal/project"
)

type Plan struct {
	Project string
	Steps   []Step // a topological sequence; services with the same position are sorted by name
}

type Step struct {
	Service string
	// OneShot is true if a selected service waits for this service to complete successfully. The
	// executor then runs it attached and reads its exit code (D11).
	OneShot bool
	// NeedsHealth is true if a selected service waits for this service with service_healthy.
	NeedsHealth bool
	Waits       []Wait // sorted by service name
}

type Wait struct {
	Service   string
	Condition string
}

// Build selects the named services (all if none) and their dependencies, and sorts them.
func Build(p *project.Project, names []string) (*Plan, error) {
	byName := map[string]project.Service{}
	for _, s := range p.Services {
		byName[s.Name] = s
	}
	if len(names) == 0 {
		for _, s := range p.Services {
			names = append(names, s.Name)
		}
	}

	// Select the services and their dependencies. A dependency that is not in the project (for
	// example, its profile is off) is an error only if it is required.
	selected := map[string]bool{}
	var visit func(string) error
	visit = func(n string) error {
		if selected[n] {
			return nil
		}
		s, ok := byName[n]
		if !ok {
			return project.Errorf("no such service: %s", strconv.Quote(n))
		}
		selected[n] = true
		for _, d := range s.DependsOn {
			if _, ok := byName[d.Service]; !ok {
				if d.Required {
					return project.Errorf("service %s depends on %s, which is not in the project", strconv.Quote(n), strconv.Quote(d.Service))
				}
				continue
			}
			if err := visit(d.Service); err != nil {
				return err
			}
		}
		return nil
	}
	for _, n := range names {
		if err := visit(n); err != nil {
			return nil, err
		}
	}

	waits := map[string][]Wait{}
	for n := range selected {
		for _, d := range byName[n].DependsOn {
			if selected[d.Service] {
				waits[n] = append(waits[n], Wait{Service: d.Service, Condition: d.Condition})
			}
		}
		sort.Slice(waits[n], func(i, j int) bool { return waits[n][i].Service < waits[n][j].Service })
	}
	if c := findCycle(selected, waits); c != nil {
		return nil, project.Errorf("dependency cycle: %s", strings.Join(quoteAll(c), " -> "))
	}

	order := topoSort(selected, waits)
	oneShot, health := map[string]bool{}, map[string]bool{}
	for _, ws := range waits {
		for _, w := range ws {
			switch w.Condition {
			case project.ConditionCompleted:
				oneShot[w.Service] = true
			case project.ConditionHealthy:
				health[w.Service] = true
			}
		}
	}
	pl := &Plan{Project: p.Name}
	for _, n := range order {
		if oneShot[n] && health[n] {
			return nil, project.Errorf("service %s: one service cannot wait for it to complete and another for it to be healthy", strconv.Quote(n))
		}
		pl.Steps = append(pl.Steps, Step{Service: n, OneShot: oneShot[n], NeedsHealth: health[n], Waits: waits[n]})
	}
	return pl, nil
}

// findCycle gives the services of one cycle, with the first service again at the end. It examines
// the services in name sequence, so the same graph gives the same cycle.
func findCycle(nodes map[string]bool, waits map[string][]Wait) []string {
	const (
		unseen = iota
		active
		done
	)
	state := map[string]int{}
	var path []string
	var dfs func(string) []string
	dfs = func(n string) []string {
		state[n] = active
		path = append(path, n)
		for _, w := range waits[n] {
			switch state[w.Service] {
			case active:
				i := slices.Index(path, w.Service)
				return append(slices.Clone(path[i:]), w.Service)
			case unseen:
				if c := dfs(w.Service); c != nil {
					return c
				}
			}
		}
		path = path[:len(path)-1]
		state[n] = done
		return nil
	}
	for _, n := range sortedKeys(nodes) {
		if state[n] == unseen {
			if c := dfs(n); c != nil {
				return c
			}
		}
	}
	return nil
}

// topoSort is Kahn's algorithm. Of the services that are ready, the first name goes first.
func topoSort(nodes map[string]bool, waits map[string][]Wait) []string {
	remaining := map[string]int{}
	dependents := map[string][]string{}
	for n := range nodes {
		remaining[n] = len(waits[n])
		for _, w := range waits[n] {
			dependents[w.Service] = append(dependents[w.Service], n)
		}
	}
	var ready, order []string
	for n, c := range remaining {
		if c == 0 {
			ready = append(ready, n)
		}
	}
	for len(ready) > 0 {
		sort.Strings(ready)
		n := ready[0]
		ready = ready[1:]
		order = append(order, n)
		for _, d := range dependents[n] {
			remaining[d]--
			if remaining[d] == 0 {
				ready = append(ready, d)
			}
		}
	}
	return order
}

// Write shows the plan for `up --dry-run`.
func (pl *Plan) Write(w io.Writer, containerName func(service string) string) error {
	for i, s := range pl.Steps {
		action := "create and start"
		switch {
		case s.OneShot:
			action = "create and run to completion (attached)"
		case s.NeedsHealth:
			action = "create, start and wait until healthy"
		}
		line := fmt.Sprintf("%d. %s (container %s): %s", i+1, s.Service, containerName(s.Service), action)
		if len(s.Waits) > 0 {
			var parts []string
			for _, wt := range s.Waits {
				parts = append(parts, wt.Service+" "+describe(wt.Condition))
			}
			line += ", after " + strings.Join(parts, ", ")
		}
		if _, err := fmt.Fprintln(w, line); err != nil {
			return err
		}
	}
	return nil
}

func describe(condition string) string {
	switch condition {
	case project.ConditionStarted:
		return "started"
	case project.ConditionCompleted:
		return "completed successfully"
	case project.ConditionHealthy:
		return "healthy"
	}
	return strconv.Quote(condition)
}

func quoteAll(ss []string) []string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = strconv.Quote(s)
	}
	return out
}

func sortedKeys(m map[string]bool) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
