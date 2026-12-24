Crates are found in the places where Cargo looks for them by default, without a `Cargo.toml`, and
external crates come from the `crate.spec` tags of a `MODULE.bazel`. Rules of removed crates are
removed.
