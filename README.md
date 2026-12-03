# pocket-id-nix

Declare Pocket ID user groups and OIDC clients in Nix, then `plan` and
`apply` them against a Pocket ID server with an admin API key. There is no
state file: every plan compares the declaration with the live server.

Each pocket-id-nix version is built for exactly one Pocket ID version
(currently **2.19.1**) and refuses to talk to a server running another version
unless you pass `--ignore-version`.

## What it manages

| Option (`pocketId.*`) | Pocket ID object | Identity |
|---|---|---|
| `groups.<k>` | user groups: `friendlyName`, `customClaims` | `name` (defaults to `<k>`) |
| `clients.<k>` | OIDC clients: every field of the client form, `allowedUserGroups` (by group name), federated credentials | `id` (the client ID) |

`<k>` is only a Nix handle. Field names are the Pocket ID API's (see
`nix/module.nix`). Clients are created with the declared `id`, so client IDs
that consumers hard-code stay valid.

Not managed: users and group membership, client logos, client secrets other
than through `sink` and `--rotate`, SCIM providers, APIs, signup tokens,
application configuration (set it with `services.pocket-id.settings`).

## Use

```nix
# flake.nix of your configuration
{
  inputs.pocket-id-nix.url = "github:jeiang/pocket-id-nix";
  outputs = {pocket-id-nix, nixpkgs, ...}: let
    pkgs = nixpkgs.legacyPackages.x86_64-linux;
  in {
    packages.x86_64-linux.pocket-id-desired =
      (pocket-id-nix.lib.evalConfig {inherit pkgs; modules = [./pocket-id.nix];}).config.pocketId.desiredFile;
  };
}
```

The module can also be imported into another module system, for example
flake-parts, so that several modules declare their own clients; build the
file there with `pkgs.writeText "pocket-id-desired.json" (builtins.toJSON config.pocketId.desired)`.

```sh
export POCKET_ID_API_KEY=...                  # or --api-key-file FILE
nix build .#pocket-id-desired
pocket-id-nix plan  -c result -o plan.json    # read-only
pocket-id-nix apply plan.json                 # or: pocket-id-nix apply -c result
```

The API key is the server's `STATIC_API_KEY` or an admin's API key. Pocket ID
2.19.1 has no read-only keys, so even `plan` needs an admin key.

Start from the live server: `pocket-id-nix import --server https://auth.example.com -o pocket-id.nix`
writes a module that declares the current groups and clients; a plan with it
shows no changes. `examples/basic.nix` shows every option kind.

Commands: `status`, `import`, `plan [--detailed-exitcode] [--rotate clients/ID]`
(exit 2 when there are changes), `apply [--allow-risky]`.

## How changes are made

- **Undeclared fields keep their live values.** Pocket ID resets omitted
  fields on update, so updates send the live client with the declared fields
  on top. Declared lists (`callbackURLs`, `allowedUserGroups`,
  `federatedIdentities`) and `customClaims` replace the live value.
- **Group membership** is not touched; users join groups through signup
  tokens, the dashboard or LDAP.
- **Stale plans are refused.** The plan stores a hash of each object; apply
  re-reads them and stops if any changed.
- **Risky changes need `--allow-risky`:** deletes, secret rotation, turning
  a client's `isGroupRestricted` off, making a client public, and adding
  callback URLs to an existing client.
- **Apply is not transactional.** It stops at the first failure and reports
  how many changes were made; the next plan starts from the new live state.
- **Undeclared objects** are listed in every plan and left alone. Set
  `pocketId.prune.groups` or `pocketId.prune.clients` to delete them. While
  LDAP is on, groups synced from LDAP are never changed, deleted or imported;
  neither are clients registered through a metadata document (CIMD). A client may not allow a group that pruning deletes.
- Pocket ID rejects or overrides some combinations, so plans reject them:
  `allowedUserGroups` without `isGroupRestricted = true` (Pocket ID clears
  them), and `pkceEnabled = false` on a public client.

### Client secrets

A secret is shown only once, when it is created. Creating a confidential
client, or rotating its secret, requires `sink.command`, an argv (no shell)
that gets the value on stdin, JSON-encoded by default:
`sink.command = ["sops" "set" "--value-stdin" "secrets.yaml" ''["app"]["oidc-client-secret"]''];`
(sops 3.11 or later). If the command fails, the new client (or the new
secret) is deleted. A client with federated credentials and no sink is
created without a secret.

`plan --rotate clients/ID` (or `apply -c ... --rotate clients/ID`) creates a
new secret, hands it to the sink, then deletes the client's old secrets.

Plan files never contain secret values.

## Development

```sh
nix develop
just test          # go vet + unit tests
just check         # nix flake check: build, tests, version pin, example
just server-test   # plan/apply tests against a throwaway local Pocket ID
```

### Updating Pocket ID

1. Update `flake.lock` to a nixpkgs whose `pocket-id` is the new version, and
   set `PinnedVersion` in `internal/pidapi/client.go`.
2. Read the diff of `backend/internal/dto` (`oidc_dto.go`,
   `user_group_dto.go`, `custom_claim_dto.go`) between the releases. Add new
   request fields to `clientScalars` in `internal/engine/snapshot.go` and to
   `nix/module.nix`; a field missing there is reset on every update.
3. `just check` and `just server-test`.
