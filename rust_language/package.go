package rust_language

import (
	"path"
	"slices"
	"sort"
	"strings"

	"github.com/bazel-contrib/bazel-gazelle/v2/language"
	"github.com/bazel-contrib/bazel-gazelle/v2/rule"

	pb "github.com/calsign/gazelle_rust/proto"
)

// rustPackage is a directory with a group of crates, what Cargo calls a package.
type rustPackage struct {
	Name     string
	Library  *pb.CargoCrateInfo
	Binaries []*pb.CargoCrateInfo
	Tests    []*pb.CargoCrateInfo
	Benches  []*pb.CargoCrateInfo
	Examples []*pb.CargoCrateInfo
	// Edition of the crates; empty for the default one.
	Edition string
	// Enabled features, sorted.
	Features []string
	// Files that every crate needs at compile time.
	CompileData []string
	// Target with the lints of the package, if any.
	LintConfig string
	// Dependency aliases: package name -> local name.
	Aliases        map[string]string
	HasBuildScript bool
}

func (pkg *rustPackage) compileData() map[string]bool {
	files := map[string]bool{}
	for _, file := range pkg.CompileData {
		files[file] = true
	}
	return files
}

func (pkg *rustPackage) setCommonAttrs(r *rule.Rule) {
	if pkg.Edition != "" {
		r.SetAttr("edition", pkg.Edition)
	}
	if len(pkg.Features) > 0 {
		r.SetAttr("crate_features", pkg.Features)
	}
}

// packageFromCargoToml describes the package of a directory's Cargo.toml, or returns nil if the
// directory has none.
func (l *rustLang) packageFromCargoToml(p *problems, args *language.GenerateArgs) *rustPackage {
	if !slices.Contains(args.RegularFiles, "Cargo.toml") {
		return nil
	}
	manifest := l.parseCargoToml(p, "Cargo.toml", args)
	if manifest == nil {
		return nil
	}
	cfg := l.GetConfig(args.Config)

	pkg := &rustPackage{
		Name:           manifest.Name,
		Library:        manifest.Library,
		Binaries:       manifest.Binaries,
		Tests:          manifest.Tests,
		Benches:        manifest.Benches,
		Examples:       manifest.Examples,
		CompileData:    []string{"Cargo.toml"},
		Aliases:        make(map[string]string),
		HasBuildScript: slices.Contains(args.RegularFiles, "build.rs"),
	}

	if manifest.Edition != cfg.DefaultEdition {
		pkg.Edition = manifest.Edition
	}

	addFeatures := func(features []string, byDefault bool) {
		for _, feature := range features {
			enabled, ok := cfg.EnabledFeatures[feature]
			if !ok {
				enabled = byDefault
			}
			if enabled {
				pkg.Features = append(pkg.Features, feature)
			}
		}
	}
	addFeatures(manifest.DefaultFeatures, cfg.DefaultFeatures)
	addFeatures(manifest.NonDefaultFeatures, false)
	sort.Strings(pkg.Features)

	for _, alias := range manifest.DependencyAliases {
		pkg.Aliases[alias.PackageName] = alias.LocalName
	}
	if cfg.ExtractCargoLints {
		pkg.LintConfig = ":workspace_lints"
	}
	return pkg
}

// packageFromLayout finds the crates of a directory in the places where Cargo looks for them when a
// Cargo.toml does not list them. The package is named after its directory. It returns nil if the
// directory has no crates.
func (l *rustLang) packageFromLayout(p *problems, args *language.GenerateArgs) *rustPackage {
	pkg := &rustPackage{
		Name:           path.Base(args.Rel),
		HasBuildScript: slices.Contains(args.RegularFiles, "build.rs"),
	}
	if args.Rel == "" {
		pkg.Name = args.Config.RepoName
	}

	if slices.Contains(l.listFiles(p, args, "src"), "lib.rs") {
		library := newCrate(pkg.Name, "src/lib.rs")
		if source := l.parseFile(p, "src/lib.rs", nil, args); source != nil {
			library.ProcMacro = source.Hints.HasProcMacro
		}
		pkg.Library = library
	}
	if slices.Contains(l.listFiles(p, args, "src"), "main.rs") {
		pkg.Binaries = append(pkg.Binaries, newCrate(pkg.Name, "src/main.rs"))
	}
	pkg.Binaries = append(pkg.Binaries, l.cratesIn(p, args, "src/bin")...)
	pkg.Tests = l.cratesIn(p, args, "tests")
	pkg.Benches = l.cratesIn(p, args, "benches")
	pkg.Examples = l.cratesIn(p, args, "examples")

	if pkg.Library == nil && len(pkg.Binaries) == 0 && len(pkg.Tests) == 0 &&
		len(pkg.Benches) == 0 && len(pkg.Examples) == 0 {
		return nil
	}
	return pkg
}

// cratesIn finds the crates of a directory where each file, and each subdirectory with a main.rs,
// is a crate.
func (l *rustLang) cratesIn(p *problems, args *language.GenerateArgs, dir string) []*pb.CargoCrateInfo {
	var crates []*pb.CargoCrateInfo
	for _, file := range l.listFiles(p, args, dir) {
		if name, ok := strings.CutSuffix(file, ".rs"); ok {
			crates = append(crates, newCrate(name, path.Join(dir, file)))
		}
	}
	for _, subdir := range l.listSubdirs(p, args, dir) {
		if slices.Contains(l.listFiles(p, args, path.Join(dir, subdir)), "main.rs") {
			crates = append(crates, newCrate(subdir, path.Join(dir, subdir, "main.rs")))
		}
	}
	return crates
}

func newCrate(name string, root string) *pb.CargoCrateInfo {
	return &pb.CargoCrateInfo{Name: name, Srcs: []string{root}}
}

func (l *rustLang) listFiles(p *problems, args *language.GenerateArgs, dir string) []string {
	files, _ := l.list(p, args, dir)
	return files
}

func (l *rustLang) listSubdirs(p *problems, args *language.GenerateArgs, dir string) []string {
	_, subdirs := l.list(p, args, dir)
	return subdirs
}

// list returns the files and subdirectories of a directory below the current one, none if it does
// not exist.
func (l *rustLang) list(p *problems, args *language.GenerateArgs, dir string) ([]string, []string) {
	parent := args.Subdirs
	if above := path.Dir(dir); above != "." {
		_, parent = l.list(p, args, above)
	}
	if !slices.Contains(parent, path.Base(dir)) {
		return nil, nil
	}
	info, err := args.Cache.GetDirInfo(path.Join(args.Rel, dir))
	if err != nil {
		p.Add(path.Join(args.Rel, dir), "%w", err)
	}
	return info.RegularFiles, info.Subdirs
}
