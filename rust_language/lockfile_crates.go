package rust_language

import (
	"os"
	"sort"
	"strings"

	"github.com/bazel-contrib/bazel-gazelle/v2/resolve"
	"github.com/bazelbuild/buildtools/build"

	pb "github.com/calsign/gazelle_rust/proto"
)

// For cargo lockfiles, we guess whether each crate is a proc_macro by checking its dependencies for
// proc-macro or proc-macro2. Sometimes this is wrong. For this purpose, we have this mapping of
// known overrides. The user can also specify additional overrides with a directive.
var procMacroOverrides map[string]bool = map[string]bool{
	"syn": false,
}

type LockfileCrates struct {
	// map from imports to package names
	Crates map[resolve.ImportSpec]string
	// map from package names to whether they are multiversion dependencies
	Multiversion map[string]bool
	// dependencies per crate, the inner map is names to versions
	DependenciesPerCrate map[string](map[string]string)
	// packages that the project itself depends on, as opposed to only its dependencies
	Declared map[string]bool
	// track which crates have been used so that we can report unused crates
	UsedCrates map[string]bool
}

func EmptyLockfileCrates() *LockfileCrates {
	return &LockfileCrates{
		Crates:               make(map[resolve.ImportSpec]string),
		Multiversion:         make(map[string]bool),
		DependenciesPerCrate: make(map[string](map[string]string)),
		Declared:             make(map[string]bool),
		UsedCrates:           make(map[string]bool),
	}
}

func (l *rustLang) ReadBazelLockfile(p *problems, path string) *LockfileCrates {
	return l.readLockfile(p, path, &pb.LockfileCratesRequest{
		Lockfile: &pb.LockfileCratesRequest_LockfilePath{LockfilePath: path},
	})
}

func (l *rustLang) ReadCargoLockfile(p *problems, path string) *LockfileCrates {
	return l.readLockfile(p, path, &pb.LockfileCratesRequest{
		Lockfile: &pb.LockfileCratesRequest_CargoLockfilePath{CargoLockfilePath: path},
	})
}

// ReadCrateSpecs reads the crates that a module file declares with crate.spec(). A spec does not
// say whether its crate is a proc macro, so those need rust_override_proc_macro.
func ReadCrateSpecs(p *problems, path string) *LockfileCrates {
	crates := EmptyLockfileCrates()

	data, err := os.ReadFile(path)
	if err != nil {
		p.Fatal(path, "failed to read crate specs: %v", err)
		return crates
	}
	file, err := build.ParseModule(path, data)
	if err != nil {
		p.Fatal(path, "failed to parse crate specs: %v", err)
		return crates
	}

	for _, stmt := range file.Stmt {
		call, ok := stmt.(*build.CallExpr)
		if !ok {
			continue
		}
		if tag, ok := call.X.(*build.DotExpr); !ok || tag.Name != "spec" {
			continue
		}
		if name := build.NewRule(call).AttrString("package"); name != "" {
			spec := resolve.ImportSpec{Lang: langName, Imp: strings.ReplaceAll(name, "-", "_")}
			crates.Crates[spec] = name
			crates.Declared[name] = true
		}
	}
	return crates
}

func (l *rustLang) readLockfile(p *problems, lockfilePath string, request *pb.LockfileCratesRequest) *LockfileCrates {
	lockfileCrates := EmptyLockfileCrates()

	response, err := l.Parser.GetLockfileCrates(request)
	if err != nil {
		p.Fatal(lockfilePath, "failed to parse lockfile crates: %v", err)
		return lockfileCrates
	}

	var requestedVersions = make(map[string](map[string]bool))

	for _, crate := range response.Crates {
		is_proc_macro := crate.ProcMacro
		if proc_macro, ok := procMacroOverrides[crate.CrateName]; ok {
			// well-known override
			// NOTE: user-defined overrides are handled in resolve.go
			is_proc_macro = proc_macro
		}

		var lang string
		if is_proc_macro {
			lang = procMacroLangName
		} else {
			lang = langName
		}

		spec := resolve.ImportSpec{
			Lang: lang,
			Imp:  crate.CrateName,
		}
		lockfileCrates.Crates[spec] = crate.Name

		if crate.WorkspaceMember {
			var dependencies = make(map[string]string)
			for _, dep := range crate.Dependencies {
				dependencies[dep.Name] = dep.Version
				if _, ok := requestedVersions[dep.Name]; !ok {
					requestedVersions[dep.Name] = make(map[string]bool)
				}
				requestedVersions[dep.Name][dep.Version] = true
			}
			lockfileCrates.DependenciesPerCrate[crate.Name] = dependencies
		}
	}

	for _, crate := range response.Crates {
		// Only a Cargo.lock has workspace members, and also lists indirect dependencies.
		_, requested := requestedVersions[crate.Name]
		if !crate.WorkspaceMember && (requested || len(lockfileCrates.DependenciesPerCrate) == 0) {
			lockfileCrates.Declared[crate.Name] = true
		}
	}

	for crate, versions := range requestedVersions {
		lockfileCrates.Multiversion[crate] = len(versions) > 1
	}

	return lockfileCrates
}

func (l *LockfileCrates) UnusedCrates(allowedUnusedCrates map[string]bool) []string {
	unusedCrates := []string{}

	for crate := range l.Declared {
		if !l.UsedCrates[crate] && !allowedUnusedCrates[crate] {
			unusedCrates = append(unusedCrates, crate)
		}
	}
	sort.Strings(unusedCrates)

	return unusedCrates
}
