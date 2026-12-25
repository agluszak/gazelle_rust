package rust_language

import (
	"context"
	"fmt"
	"path"
	"strconv"
	"strings"

	"github.com/bazel-contrib/bazel-gazelle/v2/config"
	gzerrors "github.com/bazel-contrib/bazel-gazelle/v2/errors"
	"github.com/bazel-contrib/bazel-gazelle/v2/label"
	"github.com/bazel-contrib/bazel-gazelle/v2/language"
	"github.com/bazel-contrib/bazel-gazelle/v2/resolve"
	"github.com/bazel-contrib/bazel-gazelle/v2/rule"
)

var (
	langName          string = "rust"
	procMacroLangName string = "rust_proc_macro"
)

// Available directives
var (
	// Mode to operate in. Currently supported modes:
	//  - pure_bazel (default): read sources to generate build files
	//  - generate_from_cargo: read Cargo.toml files for crate structure; read sources for
	//    dependencies
	//  - generate_from_layout: find crates where Cargo looks for them by default (src/lib.rs,
	//    src/main.rs, src/bin, tests, ...), without a Cargo.toml
	modeDirective string = "rust_mode"

	modePureBazel          string = "pure_bazel"
	modeGenerateFromCargo  string = "generate_from_cargo"
	modeGenerateFromLayout string = "generate_from_layout"

	modes = []string{modePureBazel, modeGenerateFromCargo, modeGenerateFromLayout}

	// Path to Cargo.Bazel.lock.
	// Use either rust_lockfile or rust_cargo_lockfile, not both.
	// Must also specify rust_crates_prefix.
	lockfileDirective string = "rust_lockfile"

	// Path to Cargo.lock.
	cargoLockfileDirective string = "rust_cargo_lockfile"

	// Path to the MODULE.bazel, or a file it includes, with the crate.spec() tags of a
	// crate_universe repository made by crate.from_specs().
	crateSpecsDirective string = "rust_crate_specs"

	// Label prefix for external crates, e.g. @crates//:
	cratesPrefixDirective string = "rust_crates_prefix"

	// Override whether an external crate should be considered a proc_macro crate.
	// usage: # gazelle:rust_override_proc_macro <crate name> <true|false>
	procMacroOverrideDirective string = "rust_override_proc_macro"

	// Remove an external crate from the "unused crates" warning.
	allowUnusedCrateDirective string = "rust_allow_unused_crate"

	// Enable or disable Cargo features when new generating new targets in
	// generate_from_cargo mode.
	rustFeatureDirective string = "rust_feature"

	// Enable or disable default Cargo features when generating new targets
	// in generate_from_cargo mode.
	defaultFeaturesDirective string = "rust_default_features"

	// Set the default edition.
	defaultEditionDirective string = "rust_default_edition"

	// Enable glob pattern for srcs attribute instead of listing files explicitly.
	// When enabled, generates srcs = glob(["<src_dir>/**/*.rs"]) for rust_library
	// and rust_proc_macro targets. rust_binary and cargo_build_script targets
	// continue to list files explicitly.
	srcsGlobDirective string = "rust_srcs_glob"

	// Ignore a specific import when resolving dependencies.
	// usage: # gazelle:rust_ignore_import <import name>
	ignoreImportDirective string = "rust_ignore_import"

	// Extract cargo lints from Cargo.toml files.
	// When enabled in generate_from_cargo mode, creates extract_cargo_lints targets
	// and adds lint_config attributes to all generated targets.
	extractCargoLintsDirective string = "rust_extract_cargo_lints"

	// Visibility of new targets, as a comma-separated list. Gazelle's own visibility extension
	// uses the same directive to set the default_visibility of packages.
	defaultVisibilityDirective string = "default_visibility"
)

type rustConfig struct {
	Mode               string
	LockfileCrates     *LockfileCrates
	CratesPrefix       string
	ProcMacroOverrides map[string]bool
	KindMapInverse     map[string]string
	EnabledFeatures    map[string]bool
	DefaultFeatures    bool
	DefaultEdition     string
	SrcsGlob           bool
	IgnoredImports     map[string]bool
	ExtractCargoLints  bool
	DefaultVisibility  []string
}

func (cfg *rustConfig) Clone() *rustConfig {
	copy := *cfg
	// TODO(will): intentionally don't clone LockfileCrates because we want it to persist across
	// directories, but this breaks the ability to have multiple different sets of crates in one
	// repo
	copy.ProcMacroOverrides = make(map[string]bool)
	for k, v := range cfg.ProcMacroOverrides {
		copy.ProcMacroOverrides[k] = v
	}
	copy.KindMapInverse = make(map[string]string)
	for k, v := range cfg.KindMapInverse {
		copy.KindMapInverse[k] = v
	}
	// Don't copy IgnoredImports - make rust_ignore_import local to each BUILD file
	copy.IgnoredImports = make(map[string]bool)
	return &copy
}

type scopedCrateSet struct {
	LockfileCrates      *LockfileCrates
	Pkg                 string
	AllowedUnusedCrates map[string]bool
}

type rustLang struct {
	Parser       *Parser
	AllCrateSets []scopedCrateSet
}

var (
	_ language.Language   = (*rustLang)(nil)
	_ language.OnStarter  = (*rustLang)(nil)
	_ language.Generator  = (*rustLang)(nil)
	_ language.OnFinisher = (*rustLang)(nil)
	_ config.Configurer   = (*rustLang)(nil)
	_ resolve.Indexer     = (*rustLang)(nil)
	_ resolve.Resolver    = (*rustLang)(nil)
)

func NewV2() language.Language {
	return &rustLang{}
}

func (l *rustLang) OnStart(ctx context.Context) error {
	parser, err := StartParser(ctx)
	if err != nil {
		return gzerrors.WithSeverity(gzerrors.Critical, fmt.Errorf("could not start the parser: %w", err))
	}
	l.Parser = parser
	return nil
}

func (*rustLang) Name() string { return langName }

var (
	commonDefs []string = []string{"rust_library", "rust_binary", "rust_test",
		"rust_proc_macro", "rust_shared_library", "rust_static_library"}
	protoDefs      []string = []string{"rust_proto_library", "rust_grpc_library"}
	prostDefs      []string = []string{"rust_prost_library"}
	cargoDefs      []string = []string{"cargo_build_script"}
	cargoLintsDefs []string = []string{"extract_cargo_lints"}
)

var resolvableDefs = append(
	commonDefs,
	cargoDefs...,
)

func (*rustLang) Kinds() []rule.KindInfo {
	var kinds []rule.KindInfo

	add := func(names []string, from label.Label, info rule.KindInfo) {
		for _, name := range names {
			info.Name = name
			info.LoadedFrom = from
			kinds = append(kinds, info)
		}
	}

	compiled := rule.KindInfo{
		NonEmptyAttrs:  map[string]bool{"srcs": true},
		MergeableAttrs: map[string]bool{"srcs": true, "deps": true, "proc_macro_deps": true},
		ResolveAttrs:   map[string]bool{"deps": true, "proc_macro_deps": true},
	}

	add(commonDefs, label.New("rules_rust", "rust", "defs.bzl"), compiled)
	add(protoDefs, label.New("rules_rust", "proto", "proto.bzl"), rule.KindInfo{})
	add(prostDefs, label.New("rules_rust_prost", "", "defs.bzl"), rule.KindInfo{})
	add(cargoDefs, label.New("rules_rust", "cargo", "defs.bzl"), compiled)
	add(cargoLintsDefs, label.New("rules_rust", "cargo", "defs.bzl"), rule.KindInfo{})

	return kinds
}

func (*rustLang) KnownDirectives() []string {
	return []string{modeDirective, lockfileDirective, cargoLockfileDirective, crateSpecsDirective,
		cratesPrefixDirective, procMacroOverrideDirective, allowUnusedCrateDirective,
		rustFeatureDirective, defaultFeaturesDirective, defaultEditionDirective,
		srcsGlobDirective, ignoreImportDirective, extractCargoLintsDirective,
		defaultVisibilityDirective}
}

func (l *rustLang) GetConfig(c *config.Config) *rustConfig {
	// it should have been set by Configure
	return c.Exts[l.Name()].(*rustConfig)
}

func (l *rustLang) HandleBooleanDirective(p *problems,
	directiveKey string, directiveValue string, from *rule.File) (string, bool) {
	split := strings.Split(directiveValue, " ")
	if len(split) != 2 || (split[1] != "true" && split[1] != "false") {
		p.Fatal(from, "bad %s, should be gazelle:%s <crate> <true|false>",
			directiveKey, directiveKey)
		return "", false
	}
	return split[0], split[1] == "true"
}

func (l *rustLang) Configure(ctx context.Context, args config.ConfigureArgs) error {
	c, rel, from := args.Config, args.Rel, args.File
	p := &problems{}

	var cfg *rustConfig
	if _, ok := c.Exts[l.Name()]; !ok {
		cfg = &rustConfig{
			Mode:               modePureBazel,
			LockfileCrates:     EmptyLockfileCrates(),
			CratesPrefix:       "",
			ProcMacroOverrides: make(map[string]bool),
			KindMapInverse:     make(map[string]string),
			EnabledFeatures:    make(map[string]bool),
			DefaultFeatures:    true, // enable default features by default
			DefaultEdition:     "",
			SrcsGlob:           false,
			IgnoredImports:     make(map[string]bool),
			ExtractCargoLints:  false,
			DefaultVisibility:  []string{"//visibility:public"},
		}
	} else {
		// NOTE(will): important to clone so that we don't leak state across directories
		cfg = c.Exts[l.Name()].(*rustConfig).Clone()
	}
	c.Exts[l.Name()] = cfg

	addCrateSet := func(directive rule.Directive, read func(*problems, string) *LockfileCrates) {
		// Storing the crate set in the configuration allows for multiple instances of
		// crate_universe or vendored crates in the same repo.
		lockfile := path.Join(c.RepoRoot, rel, directive.Value)
		cfg.LockfileCrates = read(p, lockfile)

		allowedUnusedCrates := make(map[string]bool)
		if from != nil {
			for _, directive := range from.Directives {
				if directive.Key == allowUnusedCrateDirective {
					allowedUnusedCrates[directive.Value] = true
				}
			}
		}

		// Track all known crate sets.
		l.AllCrateSets = append(l.AllCrateSets, scopedCrateSet{
			LockfileCrates:      cfg.LockfileCrates,
			Pkg:                 rel,
			AllowedUnusedCrates: allowedUnusedCrates,
		})
	}

	if from != nil {
		var visibility []string
		for _, directive := range from.Directives {
			if directive.Key == modeDirective {
				if !SliceContains(modes, directive.Value) {
					p.Fatal(from, "bad %s: %s, valid options are %v", modeDirective,
						directive.Value, modes)
				}
				cfg.Mode = directive.Value
			} else if directive.Key == lockfileDirective {
				addCrateSet(directive, l.ReadBazelLockfile)
			} else if directive.Key == cargoLockfileDirective {
				addCrateSet(directive, l.ReadCargoLockfile)
			} else if directive.Key == crateSpecsDirective {
				addCrateSet(directive, ReadCrateSpecs)
			} else if directive.Key == cratesPrefixDirective {
				cfg.CratesPrefix = directive.Value
			} else if directive.Key == procMacroOverrideDirective {
				key, value := l.HandleBooleanDirective(p, directive.Key, directive.Value, from)
				cfg.ProcMacroOverrides[key] = value
			} else if directive.Key == rustFeatureDirective {
				key, value := l.HandleBooleanDirective(p, directive.Key, directive.Value, from)
				cfg.EnabledFeatures[key] = value
			} else if directive.Key == defaultFeaturesDirective {
				value, err := strconv.ParseBool(directive.Value)
				if err != nil {
					p.Fatal(from, "bad %s, should be gazelle:%s <true|false>",
						directive.Key, directive.Key)
				}
				cfg.DefaultFeatures = value
			} else if directive.Key == defaultEditionDirective {
				cfg.DefaultEdition = directive.Value
			} else if directive.Key == srcsGlobDirective {
				value, err := strconv.ParseBool(directive.Value)
				if err != nil {
					p.Fatal(from, "bad %s, should be gazelle:%s <true|false>",
						directive.Key, directive.Key)
				}
				cfg.SrcsGlob = value
			} else if directive.Key == ignoreImportDirective {
				cfg.IgnoredImports[directive.Value] = true
			} else if directive.Key == extractCargoLintsDirective {
				value, err := strconv.ParseBool(directive.Value)
				if err != nil {
					p.Fatal(from, "bad %s, should be gazelle:%s <true|false>",
						directive.Key, directive.Key)
				}
				cfg.ExtractCargoLints = value
			} else if directive.Key == defaultVisibilityDirective {
				visibility = append(visibility, strings.Split(directive.Value, ",")...)
			}
		}
		// Those of a directory replace the ones of its parents.
		if len(visibility) > 0 {
			cfg.DefaultVisibility = visibility
		}
	}

	for k, v := range c.KindMap {
		cfg.KindMapInverse[v.KindName] = k
	}

	return p.Err()
}

func (l *rustLang) OnFinish(ctx context.Context) error {
	p := &problems{}

	for _, crateSet := range l.AllCrateSets {
		unusedCrates := crateSet.LockfileCrates.UnusedCrates(crateSet.AllowedUnusedCrates)
		if len(unusedCrates) > 0 {
			p.Add(crateSet.Pkg, "unused crates: [%s]", strings.Join(unusedCrates, ", "))
		}
	}

	if err := l.Parser.Stop(); err != nil {
		p.Add("", "the parser failed: %v", err)
	}
	return p.Err()
}

func (l *rustLang) GetMappedKindInverse(c *config.Config, kind string) string {
	if mapped, ok := l.GetConfig(c).KindMapInverse[kind]; ok {
		return mapped
	} else {
		return kind
	}
}
