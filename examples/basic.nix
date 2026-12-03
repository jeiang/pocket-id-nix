# Every option kind, for `nix flake check` and as a starting point.
{
  pocketId = {
    server = "https://auth.example.com";
    prune = {
      groups = true;
      clients = true;
    };

    groups = {
      admins = {
        friendlyName = "Administrators";
        customClaims.role = "admin";
      };
      grafana-viewers.friendlyName = "Grafana viewers";
    };

    clients = {
      grafana = {
        id = "5f0c7e3a-2b1d-4c8e-9a6f-0d3b7e1c2a4f";
        name = "Grafana";
        callbackURLs = ["https://grafana.example.com/login/generic_oauth"];
        isGroupRestricted = true;
        allowedUserGroups = ["admins" "grafana-viewers"];
        sink.command = ["sops" "set" "--value-stdin" "secrets.yaml" ''["grafana"]["oidc-client-secret"]''];
      };
      cli = {
        id = "example-cli";
        name = "Example CLI";
        isPublic = true;
        callbackURLs = ["http://localhost:53000/"];
      };
      ci = {
        id = "ci-pusher";
        name = "CI";
        credentials.federatedIdentities = [
          {
            issuer = "https://token.actions.githubusercontent.com";
            subject = "repo:example/repo:ref:refs/heads/main";
            jwks = "https://token.actions.githubusercontent.com/.well-known/jwks";
          }
        ];
      };
    };
  };
}
