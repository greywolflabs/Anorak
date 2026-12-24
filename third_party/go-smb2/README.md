# go-smb2, as Anorak carries it

A copy of [github.com/cloudsoda/go-smb2](https://github.com/cloudsoda/go-smb2), the Samba client of a Drive on a
Samba share (`services/anorak/driveplace/smb.go`). Anorak's `go.mod` points the module here with a `replace`.

- **Base:** commit `95be04a983b8770c7255d547aa02ee384e9882c7` (2026-11-05), pseudo-version
  `v0.0.0-20261105190815-95be04a983b8`. `go.mod`'s `require` line names it, and `make security-check` looks up
  that version's known vulnerabilities, since govulncheck can't tell a replaced module's version. That lookup fails on
  any advisory for the version, whether or not Anorak calls the affected code: update the copy then.
- **Licence:** BSD-2-Clause, in [LICENSE](LICENSE), unchanged.
- **Left out:** the tests (`*_test.go`, `testdata/`, which need a live server), `.github/`, `.gitignore` and
  upstream's README. Every other file is byte for byte the base commit's.
- **Anorak's one change:** [rename_noreplace.go](rename_noreplace.go) adds `Share.RenameNoReplace`, upstream's
  `Share.Rename` with `ReplaceIfExists = 0`, so the server refuses a taken name. That answer,
  `STATUS_OBJECT_NAME_COLLISION`, comes back as `os.ErrExist` through upstream's `accept` in `conn.go`. No upstream
  file is edited.

## Updating

1. `git clone https://github.com/cloudsoda/go-smb2` and check out the new commit.
2. Delete every file here but `README.md` and `rename_noreplace.go`, so files upstream removed don't stay, then copy
   in the clone's files, leaving out the ones listed above. `diff -r` against the clone must then show only those.
3. Compare `Share.Rename` in the new `client.go`, and the helpers it calls, with `RenameNoReplace`, and carry any
   change over.
4. Set the `require` line in Anorak's `go.mod` to the new pseudo-version (`go list -m
   github.com/cloudsoda/go-smb2@<commit>` prints it) and the base above to match, then `make tidy`.
5. `make security-check`, and after the merge the real-CLI `shares` check (`docs/anorak/install.md`), whose step 11
   sees a real Samba server refuse a taken name.
