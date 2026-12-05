# Kustomize Overlay for Authenticated Git Dependencies

This overlay builds on [`../kustomize`](../kustomize) to allow the `mcl` CMP sidecar to fetch locked HTTPS Git dependencies from private repositories using Argo CD's `GIT_ASKPASS` socket (`provideGitCreds: true`).

## What It Configures

- **`plugin.yaml` (`mcl-plugin-config` ConfigMap)**: Overrides the default image config with `provideGitCreds: true` while keeping `allowConcurrency: true` and `preserveFileMode: false`.
- **`mcl-askpass` `emptyDir` volume**: Shared solely between `argocd-repo-server` and the `mcl` sidecar at `/var/run/mcl-askpass`.
- **`ARGOCD_ASK_PASS_SOCK`**: Set to `/var/run/mcl-askpass/argocd-git-ask-pass.sock` on both `argocd-repo-server` and `mcl`.
- **`securityContext.fsGroup: 999`**: Grants the UID/GID `999` `mcl` sidecar group access to the shared socket directory.

## Usage

Render or apply directly:

```sh
kubectl kustomize examples/install/kustomize-git-auth
kubectl apply -k examples/install/kustomize-git-auth
```

If you already manage Argo CD in your own Kustomize overlay, apply [`../kustomize/argocd-repo-server-patch.yaml`](../kustomize/argocd-repo-server-patch.yaml) and [`argocd-repo-server-git-auth-patch.yaml`](./argocd-repo-server-git-auth-patch.yaml), and generate the `mcl-plugin-config` ConfigMap from [`plugin.yaml`](./plugin.yaml).

## Security & Private Network Notes

- Only enable `provideGitCreds: true` when evaluating trusted repositories. The plugin only supplies credentials for HTTPS Git URLs matching `ARGOCD_APP_SOURCE_REPO_URL`.
- If your private Git server uses an internal CA or RFC 1918 IP address, mount the CA certificate into the `mcl` container and configure `MCL_EXTERNAL_CA_FILE` and `MCL_DANGEROUS_ALLOWED_PRIVATE_DESTINATIONS` (see `.github/workflows/argo-integration.yml` and the [security guide](https://mcl.walnuts.dev/integrations/argocd/security/)).
