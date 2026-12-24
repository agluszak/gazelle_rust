mod area;

pub use area::area;

pub const HELP: &str = include_str!("help.txt");

#[cfg(test)]
mod tests {
    use tempfile::tempdir;

    #[test]
    fn works() {
        tempdir().unwrap();
    }
}
