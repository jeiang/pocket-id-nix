# pocket-id-nix module: declare Pocket ID user groups and OIDC clients.
# Evaluate with pocket-id-nix's lib.evalConfig (or import it into another
# module system) and pass config.pocketId.desiredFile to `pocket-id-nix plan -c`.
# Field names follow the Pocket ID API; unset (null) fields keep their live values.
{
  lib,
  config,
  pkgs ? null,
  ...
}: let
  t = lib.types;
  cfg = config.pocketId;

  optional = type: description:
    lib.mkOption {
      type = t.nullOr type;
      default = null;
      inherit description;
    };

  # Drop nulls (unset options) everywhere so that only declared fields remain.
  clean = v:
    if builtins.isAttrs v
    then lib.mapAttrs (_: clean) (lib.filterAttrs (_: x: x != null) v)
    else if builtins.isList v
    then map clean v
    else v;

  group = {name, ...}: {
    options = {
      name = lib.mkOption {
        type = t.str;
        default = name;
        description = "Group name, as it appears in the groups claim; identifies the group. Defaults to the attribute name.";
      };
      friendlyName = optional t.str "Display name. Defaults to `name` when the group is created.";
      customClaims = optional (t.attrsOf t.str) "Custom claims of the group's members. Declared claims replace the live set.";
    };
  };

  federatedIdentity.options = {
    issuer = lib.mkOption {
      type = t.str;
      description = "Issuer of the federated tokens.";
    };
    subject = optional t.str "Expected subject (defaults to the client ID on the server).";
    audience = optional t.str "Expected audience.";
    jwks = optional t.str "JWKS URL of the issuer. Use this or publicKeys.";
    publicKeys = optional (t.listOf (t.attrsOf t.anything)) "Public keys (JWKs) of the issuer. Use this or jwks.";
    replayProtection = optional t.bool "Reject reused federated tokens.";
  };

  client = {
    options = {
      id = lib.mkOption {
        type = t.str;
        description = "Client ID; identifies the client. Chosen at creation (2-128 characters).";
      };
      name = optional t.str "Display name. Required to create the client.";
      notes = optional t.str "Notes, shown only to admins.";
      disabled = optional t.bool "Nobody can sign in through this client, and its users are signed out. Turning it back on is a risky change.";
      callbackURLs = optional (t.listOf t.str) "Allowed redirect URIs (order does not matter).";
      logoutCallbackURLs = optional (t.listOf t.str) "Allowed post-logout redirect URIs (order does not matter).";
      backchannelLogoutURL = optional t.str "Back-channel logout URL.";
      isPublic = optional t.bool "Public client: no secret, PKCE required. Created clients default to confidential.";
      pkceEnabled = optional t.bool "Require PKCE (always on for public clients).";
      requiresReauthentication = optional t.bool "Ask users to authenticate again on every authorization.";
      requiresPushedAuthorizationRequests = optional t.bool "Require pushed authorization requests (PAR).";
      skipConsent = optional t.bool "Skip the consent screen.";
      deviceCodeEnabled = optional t.bool "Allow the device code flow (on for new clients).";
      tokenSigningAlg = optional t.str "Algorithm that signs the client's tokens, such as ES256. Empty for the server's default.";
      claimMappingPolicyId = optional t.str "ID of the claim mapping policy. Empty for the default policy.";
      launchURL = optional t.str "URL the Pocket ID dashboard opens for this client.";
      isGroupRestricted = optional t.bool "Only members of allowedUserGroups may sign in.";
      allowedUserGroups = optional (t.listOf t.str) "Names of the groups that may sign in (needs isGroupRestricted = true). Declared groups replace the live list.";
      accessTokenDurationMinutes = optional t.ints.positive "Access token lifetime in minutes.";
      refreshTokenDurationMinutes = optional t.ints.positive "Refresh token lifetime in minutes.";
      credentials = lib.mkOption {
        type = t.submodule {
          options.federatedIdentities = optional (t.listOf (t.submodule federatedIdentity)) "Federated client credentials. Declared entries replace the live list.";
        };
        default = {};
        description = "Client credentials. Secrets are managed with `sink` and `--rotate`, not here.";
      };
      sink = lib.mkOption {
        type = t.nullOr (t.submodule {
          options = {
            command = lib.mkOption {
              type = t.nonEmptyListOf t.str;
              description = "Command (argv, no shell) that receives a new client secret on stdin.";
            };
            format = lib.mkOption {
              type = t.enum ["json" "raw"];
              default = "json";
              description = "Write the secret as a JSON string (for `sops set --value-stdin`) or as raw text.";
            };
          };
        });
        default = null;
        description = "Where a new client secret goes (it is shown only once). Required to create a confidential client or rotate its secret.";
      };
    };
  };
in {
  options.pocketId = {
    server = lib.mkOption {
      type = t.nullOr t.str;
      default = null;
      example = "https://auth.example.com";
      description = "Pocket ID URL.";
    };
    prune = {
      groups = lib.mkEnableOption "deleting live groups that are not declared (LDAP groups are kept while LDAP is on)";
      clients = lib.mkEnableOption "deleting live OIDC clients that are not declared (metadata-document clients are kept)";
    };
    groups = lib.mkOption {
      type = t.attrsOf (t.submodule group);
      default = {};
      description = "User groups, by attribute handle. Membership is not managed.";
    };
    clients = lib.mkOption {
      type = t.attrsOf (t.submodule client);
      default = {};
      description = "OIDC clients, by attribute handle.";
    };

    desired = lib.mkOption {
      type = t.attrs;
      readOnly = true;
      description = "The desired state passed to pocket-id-nix.";
    };
    desiredFile = lib.mkOption {
      type = t.package;
      readOnly = true;
      description = "The desired state as a JSON file (needs `pkgs`).";
    };
  };

  config.pocketId = {
    desired = clean {
      inherit (cfg) server prune;
      groups = lib.attrValues cfg.groups;
      clients = lib.attrValues cfg.clients;
    };
    desiredFile = pkgs.writeText "pocket-id-desired.json" (builtins.toJSON cfg.desired);
  };
}
