package migrate

import (
	"context"
	"errors"
	"slices"
	"testing"
)

type fakeMigrator struct {
	name string
	res  Result
	err  error
}

func (f fakeMigrator) Name() string { return f.name }
func (f fakeMigrator) Migrate(context.Context, *Clients, Options) (Result, error) {
	return f.res, f.err
}

func migratorNames(ms []Migrator) []string {
	var names []string
	for _, m := range ms {
		names = append(names, m.Name())
	}
	return names
}

func TestDefaultRunsDependenciesFirst(t *testing.T) {
	names := migratorNames(Default())
	for _, c := range []struct{ first, then string }{
		{"applications", "phone-numbers"},
		{"phone-numbers", "sip-trunking"},
		{"phone-numbers", "messaging"},
		{"phone-numbers", "inbound-regions"},
		{"sip-trunking", "byoc-trunks"},
		{"sip-trunking", "source-ip-mappings"},
		{"sip-trunking", "inbound-regions"},
		{"connection-policies", "byoc-trunks"},
		{"ip-records", "source-ip-mappings"},
		{"messaging", "conversations"},
		{"conversations", "conversation-services"},
	} {
		first, then := slices.Index(names, c.first), slices.Index(names, c.then)
		if first < 0 || then < 0 || first > then {
			t.Errorf("%s must run before %s, got %v", c.first, c.then, names)
		}
	}
}

func TestSelect(t *testing.T) {
	defaults := []Migrator{fakeMigrator{name: "a"}, fakeMigrator{name: "b"}}
	optIn := []Migrator{fakeMigrator{name: "keys"}}
	for name, c := range map[string]struct{ only, selected, unknown []string }{
		"no names leave the opt-in out": {nil, []string{"a", "b"}, nil},
		"dependency order, not typed":   {[]string{"keys", "b", "a"}, []string{"a", "b", "keys"}, nil},
		"repeated names run once":       {[]string{"b", "b"}, []string{"b"}, nil},
		"opt-in alone":                  {[]string{"keys"}, []string{"keys"}, nil},
		"unknown names":                 {[]string{"zzz", "b", "B"}, []string{"b"}, []string{"zzz", "B"}},
	} {
		t.Run(name, func(t *testing.T) {
			selected, unknown := Select(defaults, optIn, c.only)
			if got := migratorNames(selected); !slices.Equal(got, c.selected) {
				t.Errorf("selected = %v, want %v", got, c.selected)
			}
			if !slices.Equal(unknown, c.unknown) {
				t.Errorf("unknown = %v, want %v", unknown, c.unknown)
			}
		})
	}
}

func TestAPIKeysAreOptIn(t *testing.T) {
	if names := migratorNames(Default()); slices.Contains(names, "api-keys") {
		t.Errorf("api-keys must not be in a default run: %v", names)
	}
	selected, unknown := Select(Default(), OptIn(), []string{"api-keys"})
	if got := migratorNames(selected); !slices.Equal(got, []string{"api-keys"}) || len(unknown) != 0 {
		t.Errorf("--only api-keys selects %v (unknown %v)", got, unknown)
	}
}

func TestRunRecordsEnumerationError(t *testing.T) {
	ms := []Migrator{
		fakeMigrator{name: "ok", res: Result{Resource: "ok", Items: []ItemResult{{ID: "1", Status: StatusCreated}}}},
		fakeMigrator{name: "bad", err: errors.New("enumerate failed")},
	}

	var results []Result
	err := Run(context.Background(), nil, ms, Options{}, func(r Result) { results = append(results, r) })
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("want 2 results, got %d", len(results))
	}
	// The erroring migrator gets its name filled in and a failed item.
	bad := results[1]
	if bad.Resource != "bad" || !bad.HasFailures() {
		t.Errorf("enumeration error not recorded: %+v", bad)
	}
}

// funcMigrator runs fn as its Migrate.
type funcMigrator struct {
	name string
	fn   func(context.Context) (Result, error)
}

func (f funcMigrator) Name() string { return f.name }
func (f funcMigrator) Migrate(ctx context.Context, _ *Clients, _ Options) (Result, error) {
	return f.fn(ctx)
}

func TestRunReportsEachResultBeforeTheNextStarts(t *testing.T) {
	var reported []string
	ms := []Migrator{
		fakeMigrator{name: "first"},
		funcMigrator{name: "second", fn: func(context.Context) (Result, error) {
			if len(reported) != 1 || reported[0] != "first" {
				t.Errorf("reported before second started = %v, want [first]", reported)
			}
			return Result{}, nil
		}},
	}

	err := Run(context.Background(), nil, ms, Options{}, func(r Result) { reported = append(reported, r.Resource) })
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(reported) != 2 || reported[1] != "second" {
		t.Errorf("reported = %v, want [first second]", reported)
	}
}

func TestRunStopsWhenCancelled(t *testing.T) {
	created := ItemResult{ID: "1", Status: StatusCreated, Detail: "only copy"}
	for _, tc := range []struct {
		name  string
		after []Migrator
	}{
		{"before the next migrator", []Migrator{funcMigrator{name: "next", fn: func(context.Context) (Result, error) {
			t.Error("migrator started after cancellation")
			return Result{}, nil
		}}}},
		{"during the last migrator", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ms := append([]Migrator{funcMigrator{name: "current", fn: func(context.Context) (Result, error) {
				cancel()
				return Result{Items: []ItemResult{created}}, nil
			}}}, tc.after...)

			var results []Result
			err := Run(ctx, nil, ms, Options{}, func(r Result) { results = append(results, r) })
			if !errors.Is(err, context.Canceled) {
				t.Errorf("Run() = %v, want context.Canceled", err)
			}
			if len(results) != 1 || len(results[0].Items) != 1 || results[0].Items[0] != created {
				t.Errorf("results = %+v, want the current migrator's created item", results)
			}
		})
	}
}

func TestResultCount(t *testing.T) {
	r := Result{Items: []ItemResult{
		{Status: StatusCreated}, {Status: StatusCreated}, {Status: StatusSkipped}, {Status: StatusFailed},
	}}
	if r.Count(StatusCreated) != 2 || r.Count(StatusSkipped) != 1 || r.Count(StatusFailed) != 1 {
		t.Errorf("counts wrong: %+v", r)
	}
	if !r.HasFailures() {
		t.Error("HasFailures should be true")
	}
	if (Result{}).HasFailures() {
		t.Error("empty result has no failures")
	}
}
