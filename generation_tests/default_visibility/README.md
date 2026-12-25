New targets have the visibility of the closest `default_visibility` directive. Gazelle itself sets it as the
default of packages that already have a build file, so targets in them have none of their own, and existing
targets keep theirs.
