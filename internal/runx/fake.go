package runx

import (
	"context"
	"fmt"
	"sync"
)

// Expectation matches a Cmd and scripts its outcome. Expectations are
// consulted in order; the first whose Match returns true wins and is
// consumed at most Times (0 = unlimited).
type Expectation struct {
	Match  func(Cmd) bool
	Result Result
	Err    error
	Times  int

	used int
}

// FakeRunner is the test double every package in this repo is built against —
// no test ever shells out to a real terragrunt/aws/kubectl/helm binary.
type FakeRunner struct {
	mu           sync.Mutex
	expectations []*Expectation
	calls        []Cmd
	// Default is used when no expectation matches; if nil, an unmatched call
	// fails the test loudly instead of silently succeeding.
	Default func(Cmd) (Result, error)
}

func NewFakeRunner() *FakeRunner {
	return &FakeRunner{}
}

// Expect registers an expectation and returns the FakeRunner for chaining.
func (f *FakeRunner) Expect(e Expectation) *FakeRunner {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.expectations = append(f.expectations, &e)
	return f
}

// ExpectExact is a convenience for matching on exact name+args.
func (f *FakeRunner) ExpectExact(name string, args []string, res Result, err error) *FakeRunner {
	return f.Expect(Expectation{
		Match: func(c Cmd) bool {
			if c.Name != name || len(c.Args) != len(args) {
				return false
			}
			for i := range args {
				if c.Args[i] != args[i] {
					return false
				}
			}
			return true
		},
		Result: res,
		Err:    err,
	})
}

func (f *FakeRunner) Run(_ context.Context, c Cmd) (Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, c)

	for _, e := range f.expectations {
		if e.Times > 0 && e.used >= e.Times {
			continue
		}
		if e.Match(c) {
			e.used++
			return e.Result, e.Err
		}
	}
	if f.Default != nil {
		return f.Default(c)
	}
	return Result{}, fmt.Errorf("fakerunner: unexpected command %s", c)
}

// Calls returns every command observed so far, in order.
func (f *FakeRunner) Calls() []Cmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]Cmd, len(f.calls))
	copy(out, f.calls)
	return out
}
