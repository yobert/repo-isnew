repo-isnew
----------
This is a Go tool to complement the arch linux repo-add and repo-remove scripts. You pass it a pacman database file path, a package name, and a newly created .pkg.tar.zst. It will search the database for the most recent version of the same package.
If found, the contents of the two packages will be compared for byte for byte equivilancy, except for certain lines in certain
files which are skipped for comparison. Matching of what to skip is based on file name and line prefix:

    .BUILDINFO:
      pkgver =
      pkgbuild_sha256sum =
      builddate =
      builddir =
      startdir =
    .MTREE (entire file skipped)
    .PKGINFO:
      pkgver =
      builddate =
      size =
  
Files that are not filtered are compared as binaries with https://github.com/lukechampine/blake3. Gzipped files are decompressed stream decompressed in memory before blake3 hashing, to avoid mtime differences.

All comparison is done in memory by streaming the old and new archives at the same time.

Special handling is done for ELF binaries: These sections are skipped:

    .note.go.buildid
    .go.buildinfo
    .note.gnu.build-id
    .comment
    .debug_info
    .debug_abbrev
    .debug_line
    .debug_str
    .debug_ranges
    .debug_loc
    .debug_frame
    .debug_aranges
    .debug_pubnames
    .debug_pubtypes
    .zdebug_info
    .zdebug_abbrev
    .zdebug_line
    .zdebug_str
    .zdebug_ranges
    .zdebug_loc
    .zdebug_frame
    .gopclntab

Also three special markers in .rodata are scrubbed before comparing:

    build\tvcs\.revision=[^\n]+
    build\tvcs\.time=[^\n]+
    build\tvcs\.modified=[^\n]+

If the new package is considered the same as the old package, the process returns 0. Otherwise, what files are different (specific lines are printed if filtered files don't match line by line) and the process returns 2. Other errors such as IO return 1.
