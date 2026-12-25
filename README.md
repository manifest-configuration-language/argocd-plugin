# MCL Argo CD Plugin

MCL Argo CD PluginはArgo CD Config Management Plugin SidecarとしてMCLプロジェクトを評価します。

- インストール方法・Helm Values・Kustomize Patch: [インストールガイド](https://mcl.walnuts.dev/integrations/argocd/installation/)
- Applicationの設定・パラメータ・入力ファイル追跡: [設定ガイド](https://mcl.walnuts.dev/integrations/argocd/configuration/)
- Lifecycleの変換・Sync Wave・Hook仕様: [Lifecycleガイド](https://mcl.walnuts.dev/integrations/argocd/lifecycle/)

## 複数entryのプロジェクト

Applicationの`spec.source.path`は対象となる`.mcl`ファイル群があるディレクトリです。ディレクトリ直下のすべての`.mcl`ファイルが評価され、`emit`したリソースだけがレンダリングされます。`mcl.toml`に宣言したvariantを`cluster`で選びます。

```yaml
plugin:
  name: mcl
  parameters:
    - name: cluster
      string: west
```

最寄りのプロジェクトから該当するentry・variantだけを解決し、inventoryの入力、namespace、Kubernetes Schema設定と共有の`mcl.lock`を使います。別のアプリ全体をレンダリングする必要はありません。`parameter-files`や`parameters`でinventoryの値を上書きすることはできません。`ARGOCD_ENV_*`はMCLの引数に変換しません。従来`plugin.env`を使っていた場合は明示的なPlugin Parametersへ移してください。

プロジェクトのルート、共有モジュール、include先、values、Schemaの出典をCMPのtarから除外しないでください。ローカルの展開済みツリーに`.git`がない場合は`ARGOCD_APP_SOURCE_PATH`にリポジトリルートからの相対パスを設定します。`mcl-argocd inputs`にも生成時と同じパラメータを渡してください。

`mcl-argocd version --json`は`sdkVersion`と`lockFormat`を返します。デプロイ前にCLIとSDKのリリースを揃え、CLI側で`mcl update --all`を実行して形式5のlockをコミットしてください。CMPはlockを更新しません。
