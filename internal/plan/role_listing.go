package plan

import (
	"fmt"
	"slices"
	"strings"

	"github.com/pgplex/pgschema/internal/diff"
	"github.com/pgplex/pgschema/internal/postgres"
)

// Read the statements the user will apply, including in older or edited plans.
// Only print known options, never arbitrary tokens or literals from the SQL.
func (p *Plan) roleChanges(stepType string) []nonTableChange {
	var changes []nonTableChange
	// A membership reduction may follow the initial grant in a later group.
	last := make(map[string]int)
	for _, group := range p.Groups {
		for _, step := range group.Steps {
			if step.Type != stepType || step.Operation == "" || step.Path == "" {
				continue
			}
			if step.Continuation {
				if i, ok := last[step.Path]; ok && stepType == membershipStepType && changes[i].operation == step.Operation {
					changes[i].flags = append(changes[i].flags, membershipFlags(step)...)
				}
				continue
			}
			change := nonTableChange{operation: step.Operation, path: step.Path}
			if stepType == membershipStepType {
				last[step.Path] = len(changes)
				change.flags = membershipFlags(step)
			} else if step.Operation == "create" || step.Operation == "alter" {
				change.flags = roleFlags(step)
			}
			changes = append(changes, change)
		}
	}
	if stepType == membershipStepType {
		// Several grantors can require the same change. List each option once.
		for i, change := range changes {
			slices.Sort(change.flags)
			changes[i].flags = slices.Compact(change.flags)
		}
	}
	return changes
}

// ownerChanges lists the ownership steps of a schema or a database with the
// owner each statement names.
func (p *Plan) ownerChanges(stepType string) []nonTableChange {
	var changes []nonTableChange
	for _, group := range p.Groups {
		for _, step := range group.Steps {
			if step.Type != stepType || step.Continuation || step.Operation == "" || step.Path == "" {
				continue
			}
			change := nonTableChange{operation: step.Operation, path: step.Path}
			if owner, ok := postgres.NewOwner(step.SQL); ok {
				change.flags = []string{"OWNER TO " + owner}
			}
			changes = append(changes, change)
		}
	}
	return changes
}

func roleFlags(step Step) []string {
	path := diff.SplitPath(step.Path)
	if len(path) != 1 {
		return nil
	}
	flags, ok := postgres.RoleOptionKeywords(step.SQL, step.Operation, path[0])
	if !ok {
		return nil
	}
	var options []string
	for _, flag := range []string{"superuser", "createdb", "createrole", "inherit", "login", "replication", "bypassrls"} {
		if flags[flag] {
			options = append(options, strings.ToUpper(flag))
		} else if flags["no"+flag] {
			options = append(options, "NO"+strings.ToUpper(flag))
		}
	}
	if limit, ok := postgres.RoleConnectionLimit(step.SQL, step.Operation, path[0]); ok {
		options = append(options, fmt.Sprintf("CONNECTION LIMIT %d", limit))
	}
	return options
}

func membershipFlags(step Step) []string {
	if step.Operation == "drop" {
		return nil
	}
	path := diff.SplitPath(step.Path)
	if len(path) != 2 {
		return nil
	}
	change, err := postgres.ParseMembershipStep(step.SQL, step.Operation, path[0], path[1], true)
	if err != nil {
		// Saved plans have no target version. PostgreSQL 15 uses REVOKE
		// ADMIN OPTION FOR and omits GRANTED BY on alters.
		change, err = postgres.ParseMembershipStep(step.SQL, step.Operation, path[0], path[1], false)
		if err != nil {
			return nil
		}
	}
	var options []string
	add := func(name string, value *bool) {
		if value == nil {
			return
		}
		if *value {
			options = append(options, name+" TRUE")
		} else {
			options = append(options, name+" FALSE")
		}
	}
	add("ADMIN", change.Admin)
	add("INHERIT", change.Inherit)
	add("SET", change.Set)
	return options
}
