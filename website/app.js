(function () {
  "use strict";

  var TRANSLATIONS = {
    en: {
      meta_title: "kube-apislice — Isolated API-Group Slices for Kubernetes PR Previews",
      meta_desc: "Carve out isolated API-group slices on a shared multi-tenant Kubernetes cluster so concurrent Operator and CRD pull requests run end-to-end without duplicating the staging cluster.",
      skip_link: "Skip to content",
      nav_why: "Why",
      nav_arch: "Architecture",
      nav_features: "Features",
      nav_quickstart: "Quick Start",
      nav_security: "Security",
      nav_cli: "CLI",
      nav_docs: "Docs",
      hero_eyebrow: "Kubernetes >= 1.30 · KEP-3659 ApplySet · Apache-2.0",
      hero_title_1: "Carve out isolated",
      hero_title_accent: "API-group slices",
      hero_title_2: "for PR previews.",
      hero_subtitle: "Run concurrent end-to-end previews for Kubernetes Controller &amp; Operator PRs — including CRD schema and conversion webhook changes — on a shared multi-tenant staging cluster without duplicating the cluster or modifying production Go code.",
      cta_quickstart: "Quick Start",
      cta_onboarding: "5-Min Onboarding",
      cta_github: "View on GitHub",
      stat_prod_code: "Production Go code changes required",
      stat_vaps: "Platform ValidatingAdmissionPolicies (Fail-closed)",
      stat_teardown: "Two-phase ordered teardown &amp; DeleteStalled guard",
      stat_e2e: "Automated live kind E2E proofs on every PR",
      why_kicker: "Design Rationale",
      why_title: "Why API-Group Slicing — not version separation?",
      why_desc: "Adding a PR-only API <strong>version</strong> (<code>hoge/pr-v123</code>) does not isolate reconciliation on Kubernetes API Server: all versions share one CRD and one etcd key space, so <code>main</code> and PR controllers reconcile the exact same CRs and overwrite <code>spec.versions</code>. API-group slicing (<code>pr-123.hoge/v1</code>) gives every PR its own CRD and etcd key space while connecting directly to un-duplicated shared staging policies.",
      cmp_col_approach: "Approach",
      cmp_col_etcd: "CRD / etcd Space",
      cmp_col_main: "Isolation from main",
      cmp_col_shared: "Shared Staging Policies",
      cmp_col_best: "Best For",
      cmp_row_ver_name: "Version separation",
      cmp_row_ver_etcd: "Single shared CRD & etcd space",
      cmp_row_ver_main: "Collides via conversion",
      cmp_row_ver_shared: "Direct",
      cmp_row_ver_best: "Not safe for concurrent PR isolation",
      cmp_row_grp_name: "API-Group slicing",
      cmp_row_grp_etcd: "Independent CRD & etcd",
      cmp_row_grp_main: "Zero visibility across GVKs",
      cmp_row_grp_shared: "Direct (un-duplicated)",
      cmp_row_grp_best: "PRs changing CRD schema, validation, or conversion webhooks",
      cmp_row_shard_name: "Label sharding + apiproxy",
      cmp_row_shard_etcd: "Shared base CRD (unchanged)",
      cmp_row_shard_main: "Isolated via preview-id label",
      cmp_row_shard_shared: "Direct (un-duplicated)",
      cmp_row_shard_best: "Controller logic PRs with zero API/CRD diffs",
      cmp_row_vc_name: "vCluster / Dedicated cluster",
      cmp_row_vc_etcd: "Separate API server / cluster",
      cmp_row_vc_main: "Full isolation",
      cmp_row_vc_shared: "Separated or synced",
      cmp_row_vc_best: "Untrusted PR code or fixed-GVK host integrations",
      arch_kicker: "Topology",
      arch_title: "Multi-tenant architecture that keeps staging real",
      arch_desc: "Switch between slice execution modes to see how API groups, namespaces, platform VAPs, and optional zero-code sidecars fit together on one shared cluster.",
      mode_group_tab: "Group Mode (CRD changes)",
      mode_shard_tab: "Shard Mode + apiproxy",
      mode_operator_tab: "PreviewSlice Operator (Zero-Trust CI)",
      mode_group_title: "Group Mode — Full CRD Isolation",
      mode_group_desc: "Default safe mode when CRDs, schemas, or conversion webhooks change. Zero sidecar overhead is injected.",
      mode_group_b1: "Rewrites Go AST, kubebuilder markers, Kustomize YAML, and sample CRs to pr-<id>.<baseGroup>.",
      mode_group_b2: "Runs DiffAudit (byte-for-byte inverse normalization) and independent ResidualAudit.",
      mode_group_b3: "Preserves conversion backends until every CR and runtime Namespace finishes deleting.",
      mode_group_badge: "Zero sidecar overhead",
      mode_shard_title: "Shard Mode — Shared CRD + Native Sidecar",
      mode_shard_desc: "Selected automatically by --mode=auto when a PR has zero API/CRD diffs. No Go or CRD rewriting required.",
      mode_shard_b1: "Injects PSA-restricted apislice-apiproxy native sidecar on 127.0.0.1:16443 with localhost TLS.",
      mode_shard_b2: "Rewrites list/watch selectors, fail-closes GET/HEAD/PUT/PATCH/DELETE, and prefixes dynamic namespaces.",
      mode_shard_b3: "Never creates or deletes shared base CRDs; main ignores preview-id via inject-proxy.",
      mode_shard_badge: "0 prod code changes",
      mode_operator_title: "PreviewSlice Operator — Zero-Trust CI",
      mode_operator_desc: "CI never receives ClusterRole, CRD, or TLS Secret privileges. Only PreviewSlice CR + BundleConfigMap are submitted.",
      mode_operator_b1: "apislice-ci-submitter holds a Role scoped strictly to previewslices and configmaps in apislice-system.",
      mode_operator_b2: "Operator re-runs guardrail.ValidateBundle and enforces --allowed-proxy-images and --max-active-slices.",
      mode_operator_b3: "Mints/rotates dual-CA TLS secrets (or delegates to cert-manager ClusterIssuer) and auto-requeues DeleteStalled.",
      mode_operator_badge: "In-cluster guardrail enforcement",
      pipe_1_t: "Rewrite & Codegen",
      pipe_1_d: "Go AST + markers + controller-gen",
      pipe_2_t: "DiffAudit",
      pipe_2_d: "Inverse-normalized byte check",
      pipe_3_t: "Guardrails",
      pipe_3_d: "RBAC, Webhook, CRD, PSA",
      pipe_4_t: "ResidualAudit",
      pipe_4_d: "Zero leftover baseGroup scan",
      pipe_5_t: "ApplySet & Teardown",
      pipe_5_d: "KEP-3659 prune + 7-stage delete",
      feat_kicker: "Capabilities",
      feat_title: "Built for real multi-tenant Operator workflows",
      feat_desc: "Everything needed to adopt API-group slicing safely from a single Kubebuilder repository to platform-wide CI automation.",
      f1_t: "Multi-CRD & Kustomize Overlays",
      f1_d: "Declare multiple CRDs, Validating/Mutating webhooks, and Kustomize overlays in apislice.yaml (JSON Schema validated). Scaffold it in seconds with apislice init.",
      f2_t: "Zero Production Code Changes",
      f2_d: "Use --mode=group with zero sidecar overhead, or --mode=shard via the PSA-restricted apislice-apiproxy native sidecar and staging-only inject-proxy transform.",
      f3_t: "Conversion Webhooks & Multi-Version",
      f3_d: "Automatically rewires spec.conversion.webhook to as-<id>-system with slice-local CA bundles, probes every API version on wait, and keeps conversion backends alive during DeleteStalled.",
      f4_t: "KEP-3659 ApplySet & Safe Pruning",
      f4_d: "Every slice tracks ownership via standard ApplySet parent/member labels, safely prunes removed tenant namespaces, and refuses to prune namespaces with live CRs.",
      f5_t: "7-Stage Teardown & GC CronJob",
      f5_d: "Drains CR finalizers and controller-created runtime namespaces before removing webhooks, workloads, or CRDs. Reclaims expired or stalled slices automatically with Prometheus metrics and webhook alerts.",
      f6_t: "Zero-Trust PreviewSlice Operator",
      f6_d: "CI submits only PreviewSlice CR + gzipped BundleConfigMap via a namespace-scoped Role. Operator re-validates guardrails, enforces --allowed-proxy-images and quotas, and rotates dual-CA TLS or delegates to cert-manager ClusterIssuer.",
      qs_kicker: "Quick Start",
      qs_title: "Up and running in minutes",
      qs_desc: "Install the platform control plane once on your shared staging cluster (Kubernetes >= 1.30), then run previews via CLI or reusable GitHub Actions.",
      qs_helm_note: "Installs the 5 platform VAPs, apislice-operator, GC CronJob, and low-privilege CI submitter RBAC via GHCR OCI.",
      qs_kustomize_note: "Combined production Kustomize stack (zero staging demo resources, zero duplicate objects).",
      qs_cli_note: "Scaffold apislice.yaml, validate prerequisites with doctor, preview offline with diff, then apply and cleanly delete.",
      qs_gha_note: "Reusable workflow_call with SHA-256 verified binary download, isolated kubeconfig, step summary, and sticky PR status comments.",
      btn_copy: "Copy",
      btn_copied: "Copied!",
      sec_kicker: "Defense in Depth",
      sec_title: "5 platform VAPs + zero-trust guardrails",
      sec_desc: "Pre-apply static guardrails, fail-closed Kubernetes ValidatingAdmissionPolicies, and supply-chain verification keep concurrent PR slices strictly fenced.",
      vap_1: "Prevents spoofing apislice.sh05.dev/preview-id labels on main or foreign namespaces.",
      vap_2: "Locks slice controller namespace CREATE/UPDATE/DELETE strictly to its own as-<id>-* prefix.",
      vap_3: "Fences all namespaced mutations & subresources (*/*) inside matching preview-id namespaces.",
      vap_4: "Restricts apislice-platform DELETEs solely to slice-owned resources carrying managed-by/created-by labels.",
      vap_5: "Protects apislice-* PreviewRecord ConfigMaps from confused-deputy tampering (allows apislice-bundle-* only).",
      nongoal_title: "Explicit Non-Goal: Not a sandbox for untrusted PR code",
      nongoal_desc: "Shared-cluster API-group slicing is designed for trusted internal engineering teams — never run untrusted external fork PR binaries on a shared cluster. Note also that Kubernetes skips VAP self-evaluation on VAP objects themselves, so VAP deletion protection is enforced by RBAC.",
      sec_cta: "Read 13-Scenario Threat Model",
      cli_kicker: "CLI Reference",
      cli_title: "16 composable subcommands",
      cli_desc: "Every cluster-facing command supports explicit --kubeconfig, --context, and --platform-namespace without touching your default kubeconfig.",
      cli_filter_ph: "Filter commands (e.g. proxy, gc, doctor)...",
      cli_col_cmd: "Command",
      cli_col_purpose: "Purpose",
      cli_col_flags: "Key Flags",
      cmd_render: "Offline mode resolution, rewrite, dual audits, guardrails, and ApplySet manifest emission",
      cmd_diff: "Offline dry-run plan showing mode, group, TLS, apiProxy, substitutions, and members",
      cmd_apply: "Resolve mode, build/load image, apply slice bundle, and prune removed members",
      cmd_wait: "Verify CRDs Established, rollout, EndpointSlice, and tenant DryRun=All probes",
      cmd_status: "Inspect mode, CR counts, cert expiry, apiProxy, events, scope, and stall diagnostics",
      cmd_list: "List all managed slices under the platform namespace",
      cmd_delete: "Ordered 2-phase / 7-stage teardown protecting conversion backends and shared CRDs",
      cmd_gc: "Reclaim expired or DeleteStalled slices (incl. orphan Failed/Pending PreviewSlices)",
      cmd_extend: "Extend an active slice's TTL (works for CI submitters via PreviewSlice sync)",
      cmd_logs: "Stream logs from controller and apiproxy sidecar containers",
      cmd_doctor: "Preflight diagnostics for contract, tools, 5 VAPs, operator, and ClusterIssuer",
      cmd_init: "Scaffold apislice.yaml from an existing Kubebuilder / Operator SDK repo",
      cmd_apiproxy: "Loopback HTTPS reverse proxy native sidecar for label sharding and namespace prefixing",
      cmd_inject_proxy: "Inject apiproxy --mode=main and webhook exclusions into staging manifests",
      cmd_completion: "Generate shell completion script for bash, zsh, or fish",
      cmd_version: "Print build version, commit, date, and Go runtime version",
      docs_kicker: "Documentation & Ecosystem",
      docs_title: "Explore the guides, schemas, and operations assets",
      docs_desc: "Every standalone guide is maintained in both English and Japanese with automated drift tests in CI.",
      doc_onb_t: "5-Minute Onboarding Guide",
      doc_onb_d: "Enable API-group slicing on an existing Kubebuilder or Operator SDK repository.",
      doc_tm_t: "Threat Model (T1–T13)",
      doc_tm_d: "Trust boundaries, 13 attack scenarios, VAP coverage, and production mitigations.",
      doc_readme_t: "Full Architecture Reference",
      doc_readme_d: "KEP-3659 ApplySet spec, E2E Proofs #1–#11, and CI integration details.",
      doc_schema_t: "apislice.yaml JSON Schema",
      doc_schema_d: "Draft 2020-12 schema for editor autocompletion and contract validation.",
      doc_sec_t: "Security Policy & Verification",
      doc_sec_d: "Private Vulnerability Reporting and SLSA attestation verification commands.",
      doc_obs_t: "Grafana Dashboard & Packaging",
      doc_obs_d: "Ready-to-import operator dashboard alongside Helm, Krew, and Homebrew templates.",
      footer_license: "Apache-2.0 License",
      footer_contrib: "Contributing",
      footer_coc: "Code of Conduct",
      no_results: "No matching subcommands."
    },
    ja: {
      meta_title: "kube-apislice — Kubernetes PR プレビュー向けの隔離 API Group スライス",
      meta_desc: "共有マルチテナント Kubernetes ステージングクラスタを複製せず、CRD や Conversion Webhook 変更を含む Controller / Operator PR を API Group 分離で安全に並行検証できます。",
      skip_link: "本文へスキップ",
      nav_why: "背景",
      nav_arch: "アーキテクチャ",
      nav_features: "特長",
      nav_quickstart: "クイックスタート",
      nav_security: "セキュリティ",
      nav_cli: "CLI",
      nav_docs: "ドキュメント",
      hero_eyebrow: "Kubernetes >= 1.30 · KEP-3659 ApplySet · Apache-2.0",
      hero_title_1: "共有クラスタから",
      hero_title_accent: "API Group スライス",
      hero_title_2: "を切り出して PR 検証。",
      hero_subtitle: "共有マルチテナントのステージングクラスタを複製せず、プロダクション Go コードも変更せずに、CRD スキーマや Conversion Webhook 変更を含む Kubernetes Controller / Operator PR を安全に並行 E2E 検証できます。",
      cta_quickstart: "クイックスタート",
      cta_onboarding: "5 分導入ガイド",
      cta_github: "GitHub で見る",
      stat_prod_code: "プロダクション Go コードの変更行数",
      stat_vaps: "Fail-closed のプラットフォーム VAP",
      stat_teardown: "2 段階・7 ステージの順序付き撤去",
      stat_e2e: "全 PR で自動検証する実 kind E2E 証明",
      why_kicker: "設計判断",
      why_title: "なぜ Version 分離ではなく API Group 分離なのか？",
      why_desc: "Kubernetes API Server 上で PR 専用の API <strong>Version</strong>（<code>hoge/pr-v123</code>）を追加しても Reconcile 対象は分離されません。同一 CRD・同一 etcd キー空間を共有するため、<code>main</code> と PR の両 Controller が同じ CR を処理し <code>spec.versions</code> を書き合います。API Group 分離（<code>pr-123.hoge/v1</code>）なら PR ごとに CRD / etcd を完全分離しつつ、複製不要な共有ステージングポリシーへ直結できます。",
      cmp_col_approach: "方式",
      cmp_col_etcd: "CRD / etcd 空間",
      cmp_col_main: "main との分離性",
      cmp_col_shared: "共有ステージング連携",
      cmp_col_best: "最適な用途",
      cmp_row_ver_name: "Version 分離",
      cmp_row_ver_etcd: "単一の共有 CRD / etcd 空間",
      cmp_row_ver_main: "自動変換で衝突する",
      cmp_row_ver_shared: "直結",
      cmp_row_ver_best: "並行 PR 隔離には不向き",
      cmp_row_grp_name: "API Group 分離",
      cmp_row_grp_etcd: "独立した CRD / etcd",
      cmp_row_grp_main: "GVK が異なり相互に不可視",
      cmp_row_grp_shared: "直結（複製不要）",
      cmp_row_grp_best: "CRD スキーマ・検証・Conversion Webhook を変える PR",
      cmp_row_shard_name: "ラベル Sharding + apiproxy",
      cmp_row_shard_etcd: "共有ベース CRD（無変更）",
      cmp_row_shard_main: "preview-id ラベルで分離",
      cmp_row_shard_shared: "直結（複製不要）",
      cmp_row_shard_best: "API / CRD 差分がない Controller ロジック PR",
      cmp_row_vc_name: "vCluster / 専用クラスタ",
      cmp_row_vc_etcd: "別 API Server / 別クラスタ",
      cmp_row_vc_main: "完全分離",
      cmp_row_vc_shared: "分離または同期",
      cmp_row_vc_best: "信頼できない PR コード・元 GVK 固定の外部連携",
      arch_kicker: "トポロジ",
      arch_title: "実ステージング境界を保ったマルチテナント構成",
      arch_desc: "実行モードを切り替えて、API Group・Namespace・プラットフォーム VAP・任意の無改造サイドカーが 1 つの共有クラスタ上でどう連携するか確認できます。",
      mode_group_tab: "Group モード（CRD 変更あり）",
      mode_shard_tab: "Shard モード + apiproxy",
      mode_operator_tab: "PreviewSlice Operator（ゼロトラスト CI）",
      mode_group_title: "Group モード — CRD 完全分離",
      mode_group_desc: "CRD・スキーマ・Conversion Webhook を変更する PR の安全なデフォルトモードです。サイドカー注入ゼロで稼働します。",
      mode_group_b1: "Go AST・kubebuilder marker・Kustomize YAML・サンプル CR を pr-<id>.<baseGroup> へ書き換えます。",
      mode_group_b2: "DiffAudit（逆正規化 byte-for-byte 検査）と独立 ResidualAudit の二重監査を実行します。",
      mode_group_b3: "全 CR と動的ランタイム Namespace の削除完了まで Conversion backend を維持します。",
      mode_group_badge: "サイドカーオーバーヘッド 0",
      mode_shard_title: "Shard モード — 共有 CRD + ネイティブサイドカー",
      mode_shard_desc: "API / CRD 差分がない PR では --mode=auto が自動選択します。Go や CRD の書き換えは一切不要です。",
      mode_shard_b1: "PSA restricted 準拠の apislice-apiproxy ネイティブサイドカーを 127.0.0.1:16443 に自動注入します。",
      mode_shard_b2: "list/watch の labelSelector 注入、GET/HEAD/PUT/PATCH/DELETE の fail-closed 分離、動的 NS プレフィックス変換を実行します。",
      mode_shard_b3: "共有ベース CRD の作成・削除を一切行わず、main 側は inject-proxy で preview-id を除外します。",
      mode_shard_badge: "本番コード変更 0 行",
      mode_operator_title: "PreviewSlice Operator — ゼロトラスト CI",
      mode_operator_desc: "CI へ ClusterRole・CRD・TLS Secret 権限を渡さず、PreviewSlice CR と BundleConfigMap のみ投入する構成です。",
      mode_operator_b1: "apislice-ci-submitter は apislice-system 内の previewslices / configmaps のみの最小 Role に限定されます。",
      mode_operator_b2: "Operator がクラスタ内で guardrail.ValidateBundle・--allowed-proxy-images・--max-active-slices を再検証します。",
      mode_operator_b3: "デュアル CA TLS 自動ローテーション（または cert-manager ClusterIssuer 委譲）と DeleteStalled 自動再試行を実行します。",
      mode_operator_badge: "クラスタ内 guardrail 再検証",
      pipe_1_t: "書き換え・再生成",
      pipe_1_d: "Go AST + marker + controller-gen",
      pipe_2_t: "DiffAudit",
      pipe_2_d: "逆正規化 byte-for-byte 検査",
      pipe_3_t: "Guardrails",
      pipe_3_d: "RBAC・Webhook・CRD・PSA",
      pipe_4_t: "ResidualAudit",
      pipe_4_d: "元 baseGroup 残留ゼロ検査",
      pipe_5_t: "ApplySet & 撤去",
      pipe_5_d: "KEP-3659 prune + 7 段階削除",
      feat_kicker: "主な特長",
      feat_title: "実運用のマルチテナント Operator ワークフローに対応",
      feat_desc: "単一の Kubebuilder リポジトリでの試行から、プラットフォーム全体の CI 自動化まで安全に導入できる機能群を備えています。",
      f1_t: "複数 CRD・Kustomize オーバーレイ対応",
      f1_d: "複数の CRD・Validating/Mutating Webhook・Kustomize オーバーレイを apislice.yaml（JSON Schema 検証付き）で宣言でき、apislice init で即座にひな形生成できます。",
      f2_t: "プロダクションコード変更ゼロ",
      f2_d: "サイドカー不要の --mode=group に加え、PSA restricted 準拠の apislice-apiproxy ネイティブサイドカーと staging 限定 inject-proxy で無改造 sharding が可能です。",
      f3_t: "Conversion Webhook・マルチバージョン",
      f3_d: "spec.conversion.webhook を as-<id>-system とスライス専用 CA へ自動配線し、wait で全 API バージョンを疎通検証、DeleteStalled 中も backend を維持します。",
      f4_t: "KEP-3659 ApplySet と安全な Prune",
      f4_d: "全スライスを標準 ApplySet 親・メンバーラベルで追跡し、外されたテナント Namespace を自動削除しつつ、ライブ CR 残存時は安全のため拒否します。",
      f5_t: "7 段階撤去と GC CronJob",
      f5_d: "finalizer と動的ランタイム Namespace の完了後に Webhook・Workload・CRD を撤去。期限切れや停止スライスを Prometheus メトリクス・Webhook 通知付きで自動回収します。",
      f6_t: "ゼロトラスト PreviewSlice Operator",
      f6_d: "低権限 Role で PreviewSlice CR + gzip 済み BundleConfigMap のみを投入可能。Operator が guardrail 再検証・プロキシ許可リスト・上限クォータ・デュアル CA ローテーションを一元管理します。",
      qs_kicker: "クイックスタート",
      qs_title: "数分で共有ステージングに導入",
      qs_desc: "共有ステージングクラスタ（Kubernetes >= 1.30）へプラットフォーム基盤を一度だけインストールし、CLI または再利用可能 GitHub Actions からプレビューを起動します。",
      qs_helm_note: "5 種のプラットフォーム VAP、apislice-operator、GC CronJob、低権限 CI submitter RBAC を GHCR OCI から一括導入します。",
      qs_kustomize_note: "本番向け統合 Kustomize スタック（staging デモ資源・重複オブジェクトなし）。",
      qs_cli_note: "apislice.yaml 生成、doctor 前提検査、diff オフライン確認、apply / wait / delete の基本フロー。",
      qs_gha_note: "SHA-256 検証付きバイナリ取得・分離 kubeconfig・Step Summary・sticky PR コメント更新を同梱した再利用可能 workflow_call。",
      btn_copy: "コピー",
      btn_copied: "コピーしました",
      sec_kicker: "多層防御",
      sec_title: "5 種のプラットフォーム VAP + ゼロトラスト Guardrail",
      sec_desc: "適用前静的検査、Fail-closed な Kubernetes ValidatingAdmissionPolicy、サプライチェーン検証によって並行スライスの境界を厳格に保護します。",
      vap_1: "main や他スライスの Namespace への apislice.sh05.dev/preview-id ラベルなりすましを防止します。",
      vap_2: "スライス Controller の Namespace 作成・更新・削除を自身の as-<id>-* 接頭辞配下に限定します。",
      vap_3: "全 Namespaced リソースおよびサブリソース（*/*）の変更を一致する preview-id Namespace 内に閉じ込めます。",
      vap_4: "apislice-platform の DELETE を managed-by / created-by ラベル付き所有資源のみに制限します。",
      vap_5: "apislice-* PreviewRecord ConfigMap の改ざんを防ぎ、apislice-bundle-* のみ許可します。",
      nongoal_title: "明示的な非対象: 信頼できない PR コードのサンドボックスではありません",
      nongoal_desc: "共有クラスタ上の API Group 分離は信頼できる社内開発チーム向けです。外部フォーク PR の未信頼バイナリは共有クラスタで実行しないでください。なお Kubernetes は VAP 自体の自己評価をスキップするため、VAP の削除保護は RBAC で担保しています。",
      sec_cta: "13 シナリオの脅威モデルを読む",
      cli_kicker: "CLI リファレンス",
      cli_title: "16 個の組み合わせ可能なサブコマンド",
      cli_desc: "クラスタ操作系の全コマンドはデフォルト kubeconfig を書き換えず、明示的な --kubeconfig・--context・--platform-namespace を受け取ります。",
      cli_filter_ph: "コマンドを検索（例: proxy, gc, doctor）...",
      cli_col_cmd: "コマンド",
      cli_col_purpose: "用途",
      cli_col_flags: "主なフラグ",
      cmd_render: "オフラインでのモード判定・書き換え・二重監査・guardrail 検査・ApplySet 出力",
      cmd_diff: "mode・API Group・TLS・apiProxy・置換件数・メンバー一覧の dry-run プラン表示",
      cmd_apply: "モード判定・イメージビルド/ロード・スライス適用・不要メンバー自動 prune",
      cmd_wait: "CRD Established・ロールアウト・EndpointSlice・DryRun=All プローブ完了を待機",
      cmd_status: "mode・CR 数・証明書期限・apiProxy・Events・検証範囲・停止診断を表示",
      cmd_list: "プラットフォーム Namespace 配下の全管理スライスを一覧表示",
      cmd_delete: "Conversion backend と共有 CRD を保護する 2 段階・7 ステージの順序付き撤去",
      cmd_gc: "期限切れ・DeleteStalled スライス（孤立 Failed/Pending PreviewSlice 含む）を回収",
      cmd_extend: "稼働中スライスの TTL を延長（CI submitter からの PreviewSlice 同期に対応）",
      cmd_logs: "Controller および apiproxy サイドカーコンテナのログを取得・追従",
      cmd_doctor: "契約・ローカルツール・5 種 VAP・Operator・ClusterIssuer を一括診断",
      cmd_init: "既存の Kubebuilder / Operator SDK リポジトリから apislice.yaml を自動生成",
      cmd_apiproxy: "ラベル sharding と Namespace 接頭辞変換を行うループバック HTTPS プロキシサイドカー",
      cmd_inject_proxy: "staging マニフェストへ apiproxy --mode=main と Webhook 除外条件をオフライン注入",
      cmd_completion: "bash / zsh / fish 向けシェル補完スクリプトを生成",
      cmd_version: "ビルド時の version・commit・date・Go ランタイムバージョンを表示",
      docs_kicker: "ドキュメント & エコシステム",
      docs_title: "導入ガイド・スキーマ・運用アセット",
      docs_desc: "すべての独立ドキュメントは日英バイリンガルで管理され、CI の自動ドリフト検査で整合性が保たれています。",
      doc_onb_t: "5 分導入ガイド",
      doc_onb_d: "既存の Kubebuilder / Operator SDK リポジトリへ API Group 分離を導入する手順。",
      doc_tm_t: "脅威モデル（T1〜T13）",
      doc_tm_d: "信頼境界、13 個の攻撃シナリオ、VAP 防御範囲、本番緩和策の解説。",
      doc_readme_t: "アーキテクチャ詳細リファレンス",
      doc_readme_d: "KEP-3659 ApplySet 仕様、E2E Proof #1〜#11、CI 連携詳細。",
      doc_schema_t: "apislice.yaml JSON Schema",
      doc_schema_d: "エディタ補完と契約検証に対応した Draft 2020-12 スキーマ。",
      doc_sec_t: "セキュリティポリシーと検証手順",
      doc_sec_d: "Private Vulnerability Reporting および SLSA 来歴証明の検証コマンド。",
      doc_obs_t: "Grafana ダッシュボード & 配布テンプレート",
      doc_obs_d: "そのまま取り込めるダッシュボードと Helm / Krew / Homebrew テンプレート。",
      footer_license: "Apache-2.0 ライセンス",
      footer_contrib: "コントリビューション",
      footer_coc: "行動規範",
      no_results: "一致するサブコマンドはありません。"
    }
  };

  var ARCH_DIAGRAM_STATE = {
    group: {
      titleKey: "mode_group_title",
      descKey: "mode_group_desc",
      bullets: ["mode_group_b1", "mode_group_b2", "mode_group_b3"],
      badgeKey: "mode_group_badge",
      svg: {
        platformLine1: "apislice CLI / ApplySet",
        platformLine2: "PreviewRecord + GC CronJob",
        platformBadge: "SA: apislice-platform",
        mainNote: "Base CRD untouched",
        sliceGroup: "pr-a.workloads.example.io",
        sliceCtrl: "operator pod (no sidecar)",
        sliceTls: "webhook TLS + /convert CA",
        sliceCrd: "Isolated PR CRD & etcd",
        arrowLabel: "KEP-3659 ApplySet + Guardrails",
        ciOpacity: "0.45",
        ciStroke: "#475569"
      }
    },
    shard: {
      titleKey: "mode_shard_title",
      descKey: "mode_shard_desc",
      bullets: ["mode_shard_b1", "mode_shard_b2", "mode_shard_b3"],
      badgeKey: "mode_shard_badge",
      svg: {
        platformLine1: "apislice CLI (shard mode)",
        platformLine2: "Zero Go / CRD rewrite",
        platformBadge: "SA: apislice-platform",
        mainNote: "inject-proxy (!preview-id)",
        sliceGroup: "workloads.example.io (shared)",
        sliceCtrl: "operator + apiproxy sidecar",
        sliceTls: "127.0.0.1:16443 localhost TLS",
        sliceCrd: "Shared CRD + label shard",
        arrowLabel: "Shard ApplySet (no CRDs owned)",
        ciOpacity: "0.45",
        ciStroke: "#475569"
      }
    },
    operator: {
      titleKey: "mode_operator_title",
      descKey: "mode_operator_desc",
      bullets: ["mode_operator_b1", "mode_operator_b2", "mode_operator_b3"],
      badgeKey: "mode_operator_badge",
      svg: {
        platformLine1: "apislice-operator (:8080)",
        platformLine2: "Dual-CA / cert-manager + Quota",
        platformBadge: "Zero-trust re-validation",
        mainNote: "Protected by gc-guard VAP",
        sliceGroup: "group or shard (auto)",
        sliceCtrl: "operator pod (+/- apiproxy)",
        sliceTls: "Operator-minted TLS Secret",
        sliceCrd: "Auto-requeued DeleteStalled",
        arrowLabel: "Reconciled PreviewSlice CR",
        ciOpacity: "1",
        ciStroke: "#38bdf8"
      }
    }
  };

  var currentLang = "en";
  var currentArchMode = "group";

  function detectInitialLang() {
    var params = new URLSearchParams(window.location.search);
    var q = params.get("lang");
    if (q === "en" || q === "ja") {
      return q;
    }
    try {
      var stored = window.localStorage.getItem("apislice-lang");
      if (stored === "en" || stored === "ja") {
        return stored;
      }
    } catch (_err) {
      // Ignore storage failures in restricted browsing modes.
    }
    var nav = (navigator.language || "").toLowerCase();
    return nav.indexOf("ja") === 0 ? "ja" : "en";
  }

  function applyTranslations(lang) {
    currentLang = lang === "ja" ? "ja" : "en";
    var dict = TRANSLATIONS[currentLang];
    document.documentElement.lang = currentLang;
    document.title = dict.meta_title;

    var descMeta = document.querySelector('meta[name="description"]');
    if (descMeta) {
      descMeta.setAttribute("content", dict.meta_desc);
    }

    document.querySelectorAll("[data-i18n]").forEach(function (el) {
      var key = el.getAttribute("data-i18n");
      if (Object.prototype.hasOwnProperty.call(dict, key)) {
        el.textContent = dict[key];
      }
    });

    document.querySelectorAll("[data-i18n-html]").forEach(function (el) {
      var key = el.getAttribute("data-i18n-html");
      if (Object.prototype.hasOwnProperty.call(dict, key)) {
        el.innerHTML = dict[key];
      }
    });

    document.querySelectorAll("[data-i18n-placeholder]").forEach(function (el) {
      var key = el.getAttribute("data-i18n-placeholder");
      if (Object.prototype.hasOwnProperty.call(dict, key)) {
        el.setAttribute("placeholder", dict[key]);
      }
    });

    document.querySelectorAll("[data-doc-en]").forEach(function (el) {
      var target = currentLang === "ja" ? el.getAttribute("data-doc-ja") : el.getAttribute("data-doc-en");
      if (target) {
        el.setAttribute("href", target);
      }
    });

    document.querySelectorAll(".lang-btn").forEach(function (btn) {
      btn.setAttribute("aria-pressed", btn.getAttribute("data-lang") === currentLang ? "true" : "false");
    });

    setArchMode(currentArchMode);
    updateCliFilter();

    try {
      window.localStorage.setItem("apislice-lang", currentLang);
    } catch (_err) {
      // Ignore storage failures.
    }
  }

  function applyTheme(theme) {
    var next = theme === "light" ? "light" : "dark";
    document.documentElement.setAttribute("data-theme", next);
    var sun = document.getElementById("theme-icon-sun");
    var moon = document.getElementById("theme-icon-moon");
    if (sun && moon) {
      sun.hidden = next === "light";
      moon.hidden = next !== "light";
    }
    var metaTheme = document.querySelector('meta[name="theme-color"]');
    if (metaTheme) {
      metaTheme.setAttribute("content", next === "light" ? "#f8fafc" : "#070d18");
    }
    try {
      window.localStorage.setItem("apislice-theme", next);
    } catch (_err) {
      // Ignore storage failures.
    }
  }

  function detectInitialTheme() {
    try {
      var stored = window.localStorage.getItem("apislice-theme");
      if (stored === "dark" || stored === "light") {
        return stored;
      }
    } catch (_err) {
      // Ignore storage failures.
    }
    if (window.matchMedia && window.matchMedia("(prefers-color-scheme: light)").matches) {
      return "light";
    }
    return "dark";
  }

  function setArchMode(mode) {
    if (!Object.prototype.hasOwnProperty.call(ARCH_DIAGRAM_STATE, mode)) {
      return;
    }
    currentArchMode = mode;
    var cfg = ARCH_DIAGRAM_STATE[mode];
    var dict = TRANSLATIONS[currentLang];

    document.querySelectorAll("[data-arch-mode]").forEach(function (btn) {
      btn.setAttribute("aria-selected", btn.getAttribute("data-arch-mode") === mode ? "true" : "false");
    });

    var titleEl = document.getElementById("arch-mode-title");
    var descEl = document.getElementById("arch-mode-desc");
    var listEl = document.getElementById("arch-mode-list");
    var badgeEl = document.getElementById("arch-mode-badge");
    if (titleEl) { titleEl.textContent = dict[cfg.titleKey]; }
    if (descEl) { descEl.textContent = dict[cfg.descKey]; }
    if (badgeEl) { badgeEl.textContent = dict[cfg.badgeKey]; }
    if (listEl) {
      listEl.textContent = "";
      cfg.bullets.forEach(function (k) {
        var li = document.createElement("li");
        li.textContent = dict[k];
        listEl.appendChild(li);
      });
    }

    var map = {
      "svg-platform-line1": cfg.svg.platformLine1,
      "svg-platform-line2": cfg.svg.platformLine2,
      "svg-platform-badge": cfg.svg.platformBadge,
      "svg-main-note": cfg.svg.mainNote,
      "svg-slice-group": cfg.svg.sliceGroup,
      "svg-slice-ctrl": cfg.svg.sliceCtrl,
      "svg-slice-tls": cfg.svg.sliceTls,
      "svg-slice-crd": cfg.svg.sliceCrd,
      "svg-arrow-label": cfg.svg.arrowLabel
    };
    Object.keys(map).forEach(function (id) {
      var node = document.getElementById(id);
      if (node) {
        node.textContent = map[id];
      }
    });
    var ciBox = document.getElementById("svg-ci");
    if (ciBox) {
      ciBox.setAttribute("opacity", cfg.svg.ciOpacity);
      ciBox.setAttribute("stroke", cfg.svg.ciStroke);
    }
  }

  function setupQuickStartTabs() {
    var tabs = Array.prototype.slice.call(document.querySelectorAll(".qs-tab"));
    var panes = Array.prototype.slice.call(document.querySelectorAll(".qs-pane"));

    function activate(targetTab) {
      var panelId = targetTab.getAttribute("aria-controls");
      tabs.forEach(function (tab) {
        var active = tab === targetTab;
        tab.setAttribute("aria-selected", active ? "true" : "false");
        tab.setAttribute("tabindex", active ? "0" : "-1");
      });
      panes.forEach(function (pane) {
        pane.hidden = pane.id !== panelId;
      });
    }

    tabs.forEach(function (tab, idx) {
      tab.addEventListener("click", function () {
        activate(tab);
      });
      tab.addEventListener("keydown", function (ev) {
        var nextIdx = idx;
        if (ev.key === "ArrowRight") {
          nextIdx = (idx + 1) % tabs.length;
        } else if (ev.key === "ArrowLeft") {
          nextIdx = (idx - 1 + tabs.length) % tabs.length;
        } else if (ev.key === "Home") {
          nextIdx = 0;
        } else if (ev.key === "End") {
          nextIdx = tabs.length - 1;
        } else {
          return;
        }
        ev.preventDefault();
        tabs[nextIdx].focus();
        activate(tabs[nextIdx]);
      });
    });
  }

  function setupCopyButtons() {
    document.querySelectorAll(".copy-btn").forEach(function (btn) {
      btn.addEventListener("click", function () {
        var targetId = btn.getAttribute("data-copy-target");
        var codeEl = targetId ? document.getElementById(targetId) : null;
        if (!codeEl) {
          return;
        }
        var text = codeEl.textContent || "";
        var markCopied = function () {
          btn.textContent = TRANSLATIONS[currentLang].btn_copied;
          btn.classList.add("copied");
          window.setTimeout(function () {
            btn.textContent = TRANSLATIONS[currentLang].btn_copy;
            btn.classList.remove("copied");
          }, 1600);
        };
        if (navigator.clipboard && navigator.clipboard.writeText) {
          navigator.clipboard.writeText(text).then(markCopied, function () {
            fallbackCopy(text, markCopied);
          });
        } else {
          fallbackCopy(text, markCopied);
        }
      });
    });
  }

  function fallbackCopy(text, onDone) {
    var area = document.createElement("textarea");
    area.value = text;
    area.setAttribute("readonly", "");
    area.style.position = "fixed";
    area.style.left = "-9999px";
    document.body.appendChild(area);
    area.select();
    try {
      document.execCommand("copy");
      onDone();
    } catch (_err) {
      // Ignore copy failure.
    }
    document.body.removeChild(area);
  }

  function updateCliFilter() {
    var input = document.getElementById("cli-filter");
    var tbody = document.querySelector("#cli-table tbody");
    var countEl = document.getElementById("cli-count");
    if (!input || !tbody) {
      return;
    }
    var q = (input.value || "").trim().toLowerCase();
    var existingEmpty = tbody.querySelector(".empty-row-tr");
    if (existingEmpty) {
      existingEmpty.remove();
    }
    var rows = Array.prototype.slice.call(tbody.querySelectorAll("tr"));
    var shown = 0;
    rows.forEach(function (row) {
      var match = q === "" || (row.textContent || "").toLowerCase().indexOf(q) !== -1;
      row.hidden = !match;
      if (match) {
        shown += 1;
      }
    });
    if (countEl) {
      countEl.textContent = shown + " / " + rows.length;
    }
    if (shown === 0) {
      var tr = document.createElement("tr");
      tr.className = "empty-row-tr";
      var td = document.createElement("td");
      td.colSpan = 3;
      td.className = "empty-row";
      td.textContent = TRANSLATIONS[currentLang].no_results;
      tr.appendChild(td);
      tbody.appendChild(tr);
    }
  }

  function setupMobileDrawer() {
    var toggle = document.getElementById("menu-toggle");
    var drawer = document.getElementById("mobile-drawer");
    if (!toggle || !drawer) {
      return;
    }
    toggle.addEventListener("click", function () {
      var open = drawer.classList.toggle("open");
      toggle.setAttribute("aria-expanded", open ? "true" : "false");
    });
    drawer.querySelectorAll("a").forEach(function (a) {
      a.addEventListener("click", function () {
        drawer.classList.remove("open");
        toggle.setAttribute("aria-expanded", "false");
      });
    });
  }

  document.addEventListener("DOMContentLoaded", function () {
    document.querySelectorAll(".lang-btn").forEach(function (btn) {
      btn.addEventListener("click", function () {
        applyTranslations(btn.getAttribute("data-lang"));
      });
    });

    var themeBtn = document.getElementById("theme-toggle");
    if (themeBtn) {
      themeBtn.addEventListener("click", function () {
        var cur = document.documentElement.getAttribute("data-theme") || "dark";
        applyTheme(cur === "dark" ? "light" : "dark");
      });
    }

    document.querySelectorAll("[data-arch-mode]").forEach(function (btn) {
      btn.addEventListener("click", function () {
        setArchMode(btn.getAttribute("data-arch-mode"));
      });
    });

    var filterInput = document.getElementById("cli-filter");
    if (filterInput) {
      filterInput.addEventListener("input", updateCliFilter);
    }

    setupQuickStartTabs();
    setupCopyButtons();
    setupMobileDrawer();
    applyTheme(detectInitialTheme());
    applyTranslations(detectInitialLang());
  });
}());
