package rust_language

import (
	"context"
	"sort"
	"strings"

	"github.com/bazel-contrib/bazel-gazelle/v2/label"
	"github.com/bazel-contrib/bazel-gazelle/v2/resolve"
	"github.com/bazel-contrib/bazel-gazelle/v2/rule"
)

func getCrateName(r *rule.Rule) string {
	crateName := r.AttrString("crate_name")
	if crateName == "" {
		crateName = r.Name()
	}
	return crateName
}

func (l *rustLang) Imports(ctx context.Context, args resolve.ImportsArgs) (resolve.ImportsResult, error) {
	r := args.Rule

	// return nil by default
	var specs []resolve.ImportSpec

	switch r.Kind() {
	case "rust_library":
		specs = append(specs, resolve.ImportSpec{
			Lang: l.Name(),
			Imp:  getCrateName(r),
		})
	case "rust_proc_macro":
		specs = append(specs, resolve.ImportSpec{
			Lang: procMacroLangName,
			Imp:  getCrateName(r),
		})
	case "rust_proto_library", "rust_grpc_library":
		specs = append(specs, resolve.ImportSpec{
			Lang: l.Name(),
			Imp:  r.Name(),
		})
	case "rust_prost_library":
		// rules_rust_prost derives the crate name from the proto_library target name
		protoAttr := r.AttrString("proto")
		if protoAttr != "" {
			protoLabel, err := label.Parse(protoAttr)
			if err == nil {
				crateName := strings.ReplaceAll(protoLabel.Name, "-", "_")
				specs = append(specs, resolve.ImportSpec{
					Lang: l.Name(),
					Imp:  crateName,
				})
			}
		}
	}

	return resolve.ImportsResult{Imports: specs}, nil
}

func (l *rustLang) Resolve(ctx context.Context, args resolve.ResolveArgs) error {
	c, r, from := args.Config, args.Rule, args.From
	p := &problems{}

	cfg := l.GetConfig(c)

	if SliceContains(resolvableDefs, r.Kind()) {
		ruleData := args.Imports.(RuleData)
		deps := map[label.Label]bool{}
		procMacroDeps := map[label.Label]bool{}
		// aliases map: label -> local_name (for renamed dependencies)
		aliases := map[label.Label]string{}

		// Build reverse lookup: local_name -> package_name
		localToPackage := make(map[string]string)
		for packageName, localName := range ruleData.aliases {
			localToPackage[localName] = packageName
		}

		var crateName string
		if ruleData.testedCrate != nil {
			// test crates have to depend on the tested crate to be able to import them directly
			crateName = ""
		} else {
			crateName = getCrateName(r)
		}

		for _, module := range ruleData.modules {
			response := module.response
			var imports []string

			if r.Kind() == "rust_test" {
				if ruleData.testedCrate == nil {
					// this is a standalone test
					imports = append(response.GetImports(), response.GetTestImports()...)
				} else {
					// This is a test associated with another target. Imports from ordinary
					// modules are already dependencies of that target, while ordinary imports
					// in test-only modules belong to this test.
					imports = append(imports, response.GetTestImports()...)
					if module.testOnly {
						imports = append(imports, response.GetImports()...)
					}
				}
			} else if !module.testOnly {
				imports = response.GetImports()
			}

			for _, imp := range imports {
				// Skip imports that are explicitly ignored
				if cfg.IgnoredImports[imp] {
					continue
				}

				// TODO(will): not doing this for rust_binary because this fixes the case where a
				// binary uses a library of the same name, which happens for the auto lib.rs and
				// main.rs bins/libs, but unclear if this is correct in all cases
				if crateName != "" && imp == crateName && r.Kind() != "rust_binary" {
					// you are allowed to import yourself
					continue
				}

				// Check if this import is an alias (local_name -> package_name)
				actualCrate := imp
				isAlias := false
				if packageName, ok := localToPackage[imp]; ok {
					actualCrate = packageName
					isAlias = true
				}

				is_proc_macro := false

				resolvedLabel, found := l.resolveCrate(ctx, p, cfg, args, l.Name(), actualCrate, ruleData.parentCrateName)
				if resolvedLabel != nil {
					is_proc_macro = false
				}
				if !found {
					resolvedLabel, found = l.resolveCrate(ctx, p, cfg, args, procMacroLangName, actualCrate, ruleData.parentCrateName)
					if resolvedLabel != nil {
						is_proc_macro = true
					}
				}

				if proc_macro, ok := cfg.ProcMacroOverrides[actualCrate]; ok {
					// user-defined override
					// NOTE: well-known overrides are handled in lockfile_crates.go
					is_proc_macro = proc_macro
				}

				if found {
					if resolvedLabel != nil {
						if is_proc_macro {
							procMacroDeps[*resolvedLabel] = true
						} else {
							deps[*resolvedLabel] = true
						}
						// If this was an aliased import, record the alias mapping
						if isAlias {
							aliases[*resolvedLabel] = imp
						}
					}
				} else {
					p.Add(from, "no match for %s", imp)
				}
			}
		}

		if ruleData.buildScript != nil {
			deps[*ruleData.buildScript] = true
		}

		maybeSetAttrStrings(r, "deps", finalizeDeps(deps, from))
		maybeSetAttrStrings(r, "proc_macro_deps", finalizeDeps(procMacroDeps, from))
		maybeSetAliases(r, aliases, from)
	}

	return p.Err()
}

func maybeSetAttrStrings(r *rule.Rule, attr string, val []string) {
	if len(val) > 0 {
		r.SetAttr(attr, val)
	} else {
		r.DelAttr(attr)
	}
}

// maybeSetAliases sets the aliases attribute on a rule if there are any aliases.
// The aliases attribute maps dependency labels to their local names (aliases).
func maybeSetAliases(r *rule.Rule, aliases map[label.Label]string, from label.Label) {
	if len(aliases) == 0 {
		r.DelAttr("aliases")
		return
	}

	// Convert to map[string]string with relative labels
	aliasMap := make(map[string]string)
	for lbl, localName := range aliases {
		relLabel := lbl.Rel(from.Repo, from.Pkg).String()
		aliasMap[relLabel] = localName
	}

	r.SetAttr("aliases", aliasMap)
}

func (l *rustLang) resolveCrateVersion(p *problems, cfg *rustConfig,
	parentCrateName string, crateToResolve string, from label.Label) (string, bool) {
	if parentCrateName == "" {
		p.Fatal(from, "unable to infer the parent crate name while resolving the version of %s", crateToResolve)
		return "", false
	}

	var dependencyVersions map[string]string = cfg.LockfileCrates.DependenciesPerCrate[parentCrateName]

	version, ok := dependencyVersions[crateToResolve]
	if !ok {
		p.Fatal(from, "failed to resolve the version of %s based on the Cargo lockfile", crateToResolve)
	}

	return version, ok
}

func (l *rustLang) resolveCrate(ctx context.Context, p *problems, cfg *rustConfig,
	args resolve.ResolveArgs, lang string, imp string, parentCrateName string) (*label.Label, bool) {
	c, from := args.Config, args.From
	spec := resolve.ImportSpec{
		Lang: lang,
		Imp:  imp,
	}

	if Builtins[spec.Imp] {
		return nil, true
	}

	candidates, err := args.Index.Find(ctx, c, spec, l.Name())
	if err != nil {
		p.Add(from, "%w", err)
	}

	if override, ok := resolve.FindRuleWithOverride(c, spec, l.Name()); ok {
		return &override, true
	} else if len(candidates) >= 1 {
		if len(candidates) == 1 {
			return &candidates[0].Label, true
		} else {
			candidateLabels := []string{}
			for _, candidate := range candidates {
				candidateLabels = append(candidateLabels, candidate.Label.String())
			}
			p.Add(from, "multiple matches found for %s: [%s]", spec.Imp, strings.Join(candidateLabels, ", "))
			return nil, true
		}
	} else if crate, ok := cfg.LockfileCrates.Crates[spec]; ok {
		var crateLabel label.Label
		var err error
		if cfg.LockfileCrates.Multiversion[crate] {
			version, ok := l.resolveCrateVersion(p, cfg, parentCrateName, crate, from)
			if !ok {
				return nil, true
			}
			crateLabel, err = label.Parse(cfg.CratesPrefix + crate + "-" + version)
		} else {
			crateLabel, err = label.Parse(cfg.CratesPrefix + crate)
		}

		if err != nil {
			p.Fatal(from, "bad %s: %v", cratesPrefixDirective, err)
			return nil, true
		}

		// track this crate as used
		cfg.LockfileCrates.UsedCrates[crate] = true

		return &crateLabel, true
	} else if override, ok := Provided[lang][spec.Imp]; ok {
		return &override, true
	} else {
		return nil, false
	}
}

func finalizeDeps(deps map[label.Label]bool, from label.Label) []string {
	result := make([]string, 0, len(deps))
	for label := range deps {
		result = append(result, label.Rel(from.Repo, from.Pkg).String())
	}
	sort.Strings(result)
	return result
}
