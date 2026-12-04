# MCL Argo CD Plugin

MCL Argo CD PluginはArgo CD Config Management Plugin SidecarとしてMCLプロジェクトを評価します。インストールと運用方法は[公式サイトのArgo CDガイド](https://mcl.walnuts.dev/integrations/argocd/installation/)を参照してください。

## Helm Values

Argo CD Helm Chartの`repoServer.extraContainers`へSidecarを追加し、共有ソケットと独立した一時領域をマウントしてください。SidecarのUIDは999で実行します。

```yaml
repoServer:
  volumes:
    - name: mcl-tmp
      emptyDir:
        sizeLimit: 4Gi
  extraContainers:
    - name: mcl
      image: ghcr.io/manifest-configuration-language/argocd-plugin:v0.1.1
      imagePullPolicy: IfNotPresent
      securityContext:
        runAsNonRoot: true
        runAsUser: 999
        runAsGroup: 999
        readOnlyRootFilesystem: true
        allowPrivilegeEscalation: false
        capabilities:
          drop: [ALL]
        seccompProfile:
          type: RuntimeDefault
      volumeMounts:
        - name: var-files
          mountPath: /var/run/argocd
        - name: plugins
          mountPath: /home/argocd/cmp-server/plugins
        - name: mcl-tmp
          mountPath: /tmp
      env:
        - name: ARGOCD_EXEC_TIMEOUT
          value: 10m
        - name: MCL_CACHE_DIRECTORY
          value: /tmp/mcl-cache
configs:
  params:
    server.repo.server.timeout.seconds: "660"
    controller.repo.server.timeout.seconds: "660"
```

Helm以外のインストール方法は[インストールガイド](https://mcl.walnuts.dev/integrations/argocd/installation/)を参照してください。Applicationの設定は[設定ガイド](https://mcl.walnuts.dev/integrations/argocd/configuration/)、Lifecycle変換は[Lifecycleガイド](https://mcl.walnuts.dev/integrations/argocd/lifecycle/)を参照してください。
