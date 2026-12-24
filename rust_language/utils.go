package rust_language

import (
	"errors"
	"fmt"

	gzerrors "github.com/bazel-contrib/bazel-gazelle/v2/errors"
	"github.com/bazel-contrib/bazel-gazelle/v2/label"
	"github.com/bazel-contrib/bazel-gazelle/v2/rule"
)

// problems collects what goes wrong during one call from Gazelle, so that a single call can report
// more than one problem.
type problems struct {
	errs []error
}

// Add records a problem that Gazelle reports before carrying on. It fails the run in strict mode.
func (p *problems) Add(from any, format string, args ...any) {
	p.errs = append(p.errs, errorFrom(from, format, args...))
}

// Fatal records a problem that makes Gazelle stop as soon as the current call returns.
func (p *problems) Fatal(from any, format string, args ...any) {
	p.errs = append(p.errs, gzerrors.WithSeverity(gzerrors.Critical, errorFrom(from, format, args...)))
}

func (p *problems) Err() error {
	return errors.Join(p.errs...)
}

func errorFrom(from any, format string, args ...any) error {
	err := fmt.Errorf(format, args...)

	var place string
	switch f := from.(type) {
	case label.Label:
		place = f.String()
	case string:
		place = f
	case *rule.File:
		if f != nil {
			place = f.Path
		}
	default:
		panic(fmt.Sprintf("unsupported from type: %T", from))
	}

	if place == "" {
		return err
	}
	return fmt.Errorf("%s: %w", place, err)
}

func SliceContains(slice []string, value string) bool {
	for _, item := range slice {
		if item == value {
			return true
		}
	}
	return false
}
