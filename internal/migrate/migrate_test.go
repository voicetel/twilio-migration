package migrate

import (
	"context"
	"errors"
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

func TestDefaultMigrators(t *testing.T) {
	names := make(map[string]bool)
	for _, m := range Default() {
		names[m.Name()] = true
	}
	for _, want := range []string{"phone-numbers", "applications"} {
		if !names[want] {
			t.Errorf("Default() missing %q", want)
		}
	}
}

func TestSelect(t *testing.T) {
	all := []Migrator{fakeMigrator{name: "a"}, fakeMigrator{name: "b"}}

	sel, unknown := Select(all, nil)
	if len(sel) != 2 || len(unknown) != 0 {
		t.Errorf("empty only should select all: %d %v", len(sel), unknown)
	}

	sel, unknown = Select(all, []string{"b", "zzz"})
	if len(sel) != 1 || sel[0].Name() != "b" {
		t.Errorf("select b failed: %+v", sel)
	}
	if len(unknown) != 1 || unknown[0] != "zzz" {
		t.Errorf("unknown not reported: %v", unknown)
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
