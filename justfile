# Run recipes inside the devshell: `nix develop -c just <recipe>`.

default:
    @just --list

# Vet and unit-test the Go code
test:
    go vet ./...
    go test ./...

# Flake checks (package build and unit tests, version pin, Nix module example)
check:
    nix flake check

# Plan/apply tests against a throwaway local Pocket ID server
server-test *args:
    ./scripts/server-test.sh {{args}}

# Read-only plan of DESIRED (desired-state JSON) against the live server ($POCKET_ID_API_KEY)
live-plan desired *args:
    go run ./cmd/pocket-id-nix plan -c {{desired}} --detailed-exitcode {{args}}
