(function () {
  "use strict";

  var TRANSLATIONS = {
    en: {
      meta_title: "kube-apislice — Isolated API-Group Slices for Kubernetes PR Previews",
      meta_desc: "Run concurrent Operator and CRD PR previews on a shared multi-tenant Kubernetes staging cluster using isolated API-group slices, KEP-3659 ApplySet lifecycle, and 5 fail-closed platform VAPs.",
      skip_link: "Skip to content",
      nav_why: "Why",
      nav_arch: "Architecture",
      nav_features: "Capabilities",
      nav_quickstart: "Quick Start",
      nav_security: "Security",
      nav_cli: "CLI",
      nav_docs: "Docs",
      hero_meta: "Kubernetes >= 1.30 / KEP-3659 ApplySet / Apache-2.0",
      hero_title: "Isolated API-group slices for Kubernetes PR previews.",
      hero_subtitle: "Run concurrent Operator and CRD pull-request previews on a shared multi-tenant staging cluster — without spinning up a cluster per PR or modifying production Go code.",
      cta_quickstart: "Quick Start",
      cta_onboarding: "5-min Onboarding",
      cta_github: "GitHub →",
      console_tab_group: "group",
      console_tab_shard: "shard",
      stat_prod_code: "Production Go code changes",
      stat_vaps: "Fail-closed platform policies",
      stat_teardown: "Ordered teardown & DeleteStalled",
      stat_e2e: "Verified on live kind every PR",
      why_kicker: "Design Rationale",
      why_title: "Why API-group slicing instead of version separation?",
      why_desc: "Adding a PR-only API <strong>version</strong> (<code>hoge/pr-v123</code>) does not isolate controllers: every version shares one CRD object and one etcd key space, so <code>main</code> and PR controllers reconcile the same CRs and overwrite <code>spec.versions</code>. Slicing the <strong>API group</strong> (<code>pr-123.hoge/v1</code>) gives each PR its own CRD and etcd prefix while reusing un-duplicated shared staging policies.",
      contrast_bad_title: "Version separation collides in etcd",
      contrast_bad_note: "API server converts between v1 and pr-v123 on read/write. Both controllers fight over the same object and CRD spec.versions.",
      contrast_good_title: "API-group slicing isolates CRD & etcd",
      contrast_good_note: "Distinct GVKs mean zero cross-visibility between main and concurrent PRs, while standard Deployments/Services hit shared staging directly.",
      cmp_col_approach: "Approach",
      cmp_col_etcd: "CRD / etcd Space",
      cmp_col_main: "Isolation from main",
      cmp_col_shared: "Shared Staging",
      cmp_col_best: "Recommended Use",
      cmp_tag_primary: "kube-apislice · Default",
      cmp_tag_secondary: "kube-apislice · Auto fast path",
      cmp_tag_avoid: "Anti-pattern",
      cmp_tag_alt: "Alternative",
      cmp_row_grp_name: "API-group slicing",
      cmp_row_grp_etcd: "Independent CRD & etcd",
      cmp_row_grp_main: "Zero visibility across GVKs",
      cmp_row_grp_shared: "Direct (un-duplicated)",
      cmp_row_grp_best: "PRs modifying CRD schema, validation, or conversion webhooks",
      cmp_row_shard_name: "Label sharding + apiproxy",
      cmp_row_shard_etcd: "Shared base CRD (unchanged)",
      cmp_row_shard_main: "Isolated via preview-id label",
      cmp_row_shard_shared: "Direct (un-duplicated)",
      cmp_row_shard_best: "Controller logic PRs with zero API/CRD diff",
      cmp_row_ver_name: "Version separation",
      cmp_row_ver_etcd: "Single shared CRD & etcd",
      cmp_row_ver_main: "Collides via conversion",
      cmp_row_ver_shared: "Direct",
      cmp_row_ver_best: "Avoid for concurrent PR previews",
      cmp_row_vc_name: "vCluster / Dedicated cluster",
      cmp_row_vc_etcd: "Separate API server",
      cmp_row_vc_main: "Full isolation",
      cmp_row_vc_shared: "Separated or synced",
      cmp_row_vc_best: "Untrusted external PRs or fixed-GVK host integrations",
      why_decision: "<strong>Rule of thumb:</strong> Use <code>--mode=auto</code> on shared staging — it picks <strong>shard</strong> when API/CRD files are unchanged and switches automatically to <strong>group</strong> when schemas or webhooks change. Reserve dedicated clusters for untrusted fork PR code.",
      arch_kicker: "Topology",
      arch_title: "Multi-tenant topology on one staging cluster",
      arch_desc: "Switch execution modes to inspect how control-plane privileges, API groups, sidecars, and un-duplicated staging policies connect.",
      mode_group_tab: "Group Mode",
      mode_shard_tab: "Shard + apiproxy",
      mode_operator_tab: "PreviewSlice Operator",
      mode_group_title: "Group Mode — Full CRD Isolation",
      mode_group_desc: "Default safe mode when CRDs, schemas, or conversion webhooks change. Zero sidecar overhead is injected.",
      mode_group_b1: "Supports multi-API-group (crds[].group) via go-ast rewrite (Go AST, markers, Kustomize) or manifest-only (--manifest-source, preserving webhook paths).",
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
      svg_cluster_label: "SHARED MULTI-TENANT STAGING CLUSTER (K8s >= 1.30)",
      svg_legend_ctrl: "ApplySet / Operator control",
      svg_legend_shared: "Standard Deployment / Service",
      svg_isolation_group: "Distinct GVK (no cross-watch)",
      svg_isolation_shard: "preview-id label fence",
      svg_isolation_operator: "GVK or label fence (enforced)",
      svg_shared_arrow_label: "Standard Deploy / Service",
      svg_shared_title: "UN-DUPLICATED SHARED STAGING SUBSTRATE",
      svg_shared_col1: "Prefix & label fencing",
      svg_shared_col3: "Real admission rules",
      pipe_1_t: "Rewrite & Codegen",
      pipe_1_d: "Go AST + controller-gen (or manifest-only)",
      pipe_2_t: "DiffAudit",
      pipe_2_d: "Inverse-normalized byte check",
      pipe_3_t: "Guardrails",
      pipe_3_d: "RBAC, Webhook, CRD, PSA",
      pipe_4_t: "ResidualAudit",
      pipe_4_d: "Zero leftover base groups scan",
      pipe_5_t: "ApplySet & Teardown",
      pipe_5_d: "KEP-3659 prune + 7-stage delete",
      feat_kicker: "Capabilities",
      feat_title: "Engineered for multi-tenant Operator workflows",
      feat_desc: "Adopt API-group slicing incrementally — from a single Kubebuilder repository to platform-wide zero-trust CI.",
      f1_t: "Multi-CRD, multi-group & manifest-only",
      f1_d: "Declare multiple CRDs, per-CRD API groups (crds[].group), Kustomize overlays, and rewriteStrategy: manifest-only (--manifest-source) in apislice.yaml (JSON Schema validated). Scaffold it with apislice init.",
      f2_t: "Zero production Go changes",
      f2_d: "Run --mode=group with no sidecar, or --mode=shard via the PSA-restricted apislice-apiproxy native sidecar and staging-only inject-proxy transform.",
      f3_t: "Conversion webhooks & CA wiring",
      f3_d: "Rewires spec.conversion.webhook to as-<id>-system with slice-local CA bundles, probes every API version on wait, and keeps backends alive during DeleteStalled.",
      f4_t: "KEP-3659 ApplySet & safe pruning",
      f4_d: "Tracks slice ownership with standard ApplySet parent/member labels, prunes removed tenant namespaces automatically, and refuses to prune namespaces with live CRs.",
      f5_t: "7-stage delete & GC CronJob",
      f5_d: "Drains CR finalizers and dynamic runtime namespaces before removing webhooks, workloads, or CRDs. Reclaims expired or stalled slices with Prometheus metrics and webhook alerts.",
      f6_t: "PreviewSlice Operator",
      f6_d: "CI submits only PreviewSlice CR + gzipped BundleConfigMap via a namespace-scoped Role. Operator re-runs guardrails, enforces --allowed-extra-resources (:readonly; secrets always forbidden), --allowed-proxy-images, and quotas, and rotates dual-CA TLS or delegates to cert-manager.",
      proof_bar_text: "Every pull request executes 12 live E2E proofs on an isolated kind cluster — covering multi-CRD overlays, conversion webhooks, vanilla-operator zero-code sharding, manifest-only multi-group with transform-cr and read-only RBAC, and zero-trust Operator rejections.",
      proof_bar_link: "See Proof #1–#12 →",
      qs_kicker: "Quick Start",
      qs_title: "Install once, preview every PR",
      qs_desc: "Deploy the platform control plane on a shared staging cluster (Kubernetes >= 1.30), then launch previews from the CLI or reusable GitHub Actions.",
      qs_helm_note: "Installs the 5 platform VAPs, apislice-operator, GC CronJob, and low-privilege CI submitter RBAC via GHCR OCI.",
      qs_kustomize_note: "Combined production Kustomize stack — zero staging demo resources and zero duplicate objects.",
      qs_cli_note: "Scaffold apislice.yaml, verify prerequisites with doctor, preview offline with diff, then apply and cleanly delete.",
      qs_gha_note: "Reusable workflow_call with SHA-256 verified binary download, isolated kubeconfig, step summary, and sticky PR comments.",
      qs_footnote: "<strong>Safety note:</strong> All cluster-facing commands accept explicit <code>--kubeconfig</code> and <code>--context</code> flags and never modify <code>~/.kube/config</code>. Run <code>make e2e</code> to test against an isolated <code>kind</code> cluster.",
      btn_copy: "Copy",
      btn_copied: "Copied",
      sec_kicker: "Defense in Depth",
      sec_title: "5 platform ValidatingAdmissionPolicies",
      sec_desc: "Pre-apply static guardrails run before YAML leaves CI; fail-closed admission policies enforce tenant and state boundaries inside the API server.",
      vap_col_name: "Policy",
      vap_col_scope: "Scope & Operations",
      vap_col_rule: "Enforcement Rule",
      vap_col_mode: "Failure Policy",
      vap_1: "Blocks spoofing apislice.sh05.dev/preview-id on main or foreign namespaces.",
      vap_2: "Locks slice controller namespace mutations strictly to its own as-<id>-* prefix (excluding -system).",
      vap_3: "Fences all namespaced mutations and subresources inside matching preview-id namespaces; allows events/leases only in -system.",
      vap_4: "Restricts apislice-platform DELETEs solely to slice-owned resources labeled managed-by=apislice or created-by=preview-controller.",
      vap_5: "Protects apislice-* PreviewRecord ConfigMaps from confused-deputy tampering while allowing apislice-bundle-* submissions.",
      ctrl_prov: "actions/attest@v4 SLSA + SBOM",
      ctrl_static: "CodeQL (Go, Actions) · OpenSSF Scorecard",
      ctrl_vuln: "govulncheck (3 modules) · Trivy fs/image",
      ctrl_runtime: "distroless:nonroot (65532) · PSA restricted",
      nongoal_title: "Explicit Non-Goal: Not a sandbox for untrusted PR code",
      nongoal_desc: "Shared-cluster API-group slicing targets trusted internal engineering teams — never run untrusted external fork PR binaries on a shared cluster. Because Kubernetes skips VAP self-evaluation on VAP objects themselves, VAP deletion protection is enforced via RBAC.",
      sec_cta: "Read Threat Model (T1–T13)",
      cli_kicker: "CLI Reference",
      cli_title: "17 composable subcommands",
      cli_desc: "Filter by category or keyword. Every cluster-facing command supports explicit --kubeconfig, --context, and --platform-namespace.",
      cat_all: "All",
      cat_lifecycle: "Lifecycle",
      cat_inspect: "Inspect & Ops",
      cat_proxy: "Zero-Code Proxy",
      cat_setup: "Setup",
      cli_filter_ph: "Search commands or flags...",
      cli_col_cmd: "Command",
      cli_col_purpose: "Purpose",
      cli_col_flags: "Key Flags",
      cmd_render: "Offline mode resolution, rewrite (go-ast or manifest-only), dual audits, guardrails, and ApplySet manifest emission",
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
      cmd_transform_cr: "Rewrite multi-document CR YAML offline (group apiVersion or shard label) with namespace prefix/map",
      cmd_completion: "Generate shell completion script for bash, zsh, or fish",
      cmd_version: "Print build version, commit, date, and Go runtime version",
      docs_kicker: "Documentation",
      docs_title: "Guides, schemas, and operational assets",
      docs_desc: "Every standalone guide is maintained in English and Japanese with automated drift tests in CI.",
      doc_onb_t: "5-Minute Onboarding Guide",
      doc_onb_d: "Enable API-group slicing on an existing Kubebuilder or Operator SDK repository.",
      doc_tm_t: "Threat Model (T1–T13)",
      doc_tm_d: "Trust boundaries, 13 attack scenarios, VAP coverage, and production mitigations.",
      doc_readme_t: "Full Architecture Reference",
      doc_readme_d: "KEP-3659 ApplySet spec, E2E Proofs #1–#12, and CI integration details.",
      doc_guide_t: "Codebase Guide & Reading Map",
      doc_guide_d: "Mermaid flow diagrams, 15-package map, and 8-point pre-v0.1.0 review checklist.",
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
      meta_desc: "共有マルチテナント Kubernetes ステージングクラスタを複製せず、CRD や Conversion Webhook 変更を含む Controller / Operator PR を API Group 分離で並行検証できます。",
      skip_link: "本文へスキップ",
      nav_why: "背景",
      nav_arch: "アーキテクチャ",
      nav_features: "機能",
      nav_quickstart: "クイックスタート",
      nav_security: "セキュリティ",
      nav_cli: "CLI",
      nav_docs: "ドキュメント",
      hero_meta: "Kubernetes >= 1.30 / KEP-3659 ApplySet / Apache-2.0",
      hero_title: "共有クラスタで安全に PR 検証する API Group スライス。",
      hero_subtitle: "PR ごとにクラスタを複製せず、プロダクション Go コードも変えずに、CRD や Conversion Webhook の変更を含む Operator PR を共有ステージング上で並行 E2E 検証できます。",
      cta_quickstart: "クイックスタート",
      cta_onboarding: "5 分導入ガイド",
      cta_github: "GitHub →",
      console_tab_group: "group",
      console_tab_shard: "shard",
      stat_prod_code: "プロダクション Go コード変更",
      stat_vaps: "Fail-closed プラットフォーム VAP",
      stat_teardown: "順序付き撤去と DeleteStalled 保護",
      stat_e2e: "全 PR で検証する実 kind E2E",
      why_kicker: "設計判断",
      why_title: "なぜ Version 分離ではなく API Group 分離なのか",
      why_desc: "PR 専用の API <strong>Version</strong>（<code>hoge/pr-v123</code>）を追加しても、Controller の監視対象は分離されません。全 Version が単一の CRD と同一の etcd キー空間を共有するため、<code>main</code> と PR の両方が同じ CR を処理し <code>spec.versions</code> を書き合います。<strong>API Group</strong>（<code>pr-123.hoge/v1</code>）を切れば、CRD と etcd プレフィックスを完全分離しつつ共有ステージング基盤をそのまま利用できます。",
      contrast_bad_title: "Version 分離は etcd 上で衝突する",
      contrast_bad_note: "API Server が読み書きのたびに v1 と pr-v123 を相互変換するため、同じ CR と CRD spec.versions を取り合います。",
      contrast_good_title: "API Group 分離なら CRD と etcd が独立する",
      contrast_good_note: "GVK が別物になるため main や他の PR と相互に見えず、標準 Deployment / Service は共有ステージングへ直結します。",
      cmp_col_approach: "方式",
      cmp_col_etcd: "CRD / etcd 空間",
      cmp_col_main: "main との分離",
      cmp_col_shared: "共有ステージング",
      cmp_col_best: "使いどころ",
      cmp_tag_primary: "kube-apislice · 標準推奨",
      cmp_tag_secondary: "kube-apislice · 自動高速パス",
      cmp_tag_avoid: "非推奨",
      cmp_tag_alt: "代替手段",
      cmp_row_grp_name: "API Group 分離",
      cmp_row_grp_etcd: "CRD・etcd ともに独立",
      cmp_row_grp_main: "GVK が異なり相互に不可視",
      cmp_row_grp_shared: "直結（複製不要）",
      cmp_row_grp_best: "CRD スキーマ・検証・Conversion Webhook を変える PR",
      cmp_row_shard_name: "ラベル Sharding + apiproxy",
      cmp_row_shard_etcd: "共有ベース CRD（無変更）",
      cmp_row_shard_main: "preview-id ラベルで分離",
      cmp_row_shard_shared: "直結（複製不要）",
      cmp_row_shard_best: "API / CRD 差分がない Controller ロジック PR",
      cmp_row_ver_name: "Version 分離",
      cmp_row_ver_etcd: "単一 CRD・同一 etcd キー",
      cmp_row_ver_main: "自動変換で衝突する",
      cmp_row_ver_shared: "直結",
      cmp_row_ver_best: "並行 PR プレビューには使わない",
      cmp_row_vc_name: "vCluster / 専用クラスタ",
      cmp_row_vc_etcd: "別 API Server",
      cmp_row_vc_main: "完全分離",
      cmp_row_vc_shared: "分離または同期が必要",
      cmp_row_vc_best: "未信頼の外部 PR や GVK 固定の外部連携",
      why_decision: "<strong>選び方の目安:</strong> 共有ステージングでは <code>--mode=auto</code> を使えば、API / CRD 差分がない PR は <strong>shard</strong>、スキーマや Webhook 変更がある PR は <strong>group</strong> が自動で選ばれます。未信頼の外部フォーク PR は専用クラスタを使ってください。",
      arch_kicker: "トポロジ",
      arch_title: "1 つの共有ステージング上でのマルチテナント構成",
      arch_desc: "実行モードを切り替えると、コントロールプレーンの権限・API Group・サイドカー・共有ステージング基盤の接続関係を確認できます。",
      mode_group_tab: "Group モード",
      mode_shard_tab: "Shard + apiproxy",
      mode_operator_tab: "PreviewSlice Operator",
      mode_group_title: "Group モード — CRD 完全分離",
      mode_group_desc: "CRD・スキーマ・Conversion Webhook を変更する PR の安全な標準モードです。サイドカー注入は行いません。",
      mode_group_b1: "複数 API Group（crds[].group）を go-ast 書き換え（Go AST・marker・Kustomize）または manifest-only（--manifest-source・Webhook パス保持）で扱います。",
      mode_group_b2: "DiffAudit（逆正規化 byte-for-byte 検査）と独立 ResidualAudit の二重監査を通します。",
      mode_group_b3: "全 CR と動的ランタイム Namespace の削除完了まで Conversion backend を維持します。",
      mode_group_badge: "サイドカーオーバーヘッド 0",
      mode_shard_title: "Shard モード — 共有 CRD + ネイティブサイドカー",
      mode_shard_desc: "API / CRD 差分がない PR では --mode=auto が自動選択します。Go や CRD の書き換えは不要です。",
      mode_shard_b1: "PSA restricted 準拠の apislice-apiproxy ネイティブサイドカーを 127.0.0.1:16443 に自動注入します。",
      mode_shard_b2: "list/watch の labelSelector 注入、GET/HEAD/PUT/PATCH/DELETE の fail-closed 分離、動的 NS 接頭辞変換を実行します。",
      mode_shard_b3: "共有ベース CRD は作成・削除せず、main 側は inject-proxy で preview-id を除外します。",
      mode_shard_badge: "本番コード変更 0 行",
      mode_operator_title: "PreviewSlice Operator — ゼロトラスト CI",
      mode_operator_desc: "CI に ClusterRole・CRD・TLS Secret の権限を渡さず、PreviewSlice CR と BundleConfigMap のみ投入します。",
      mode_operator_b1: "apislice-ci-submitter は apislice-system 内の previewslices と configmaps のみに絞った最小 Role です。",
      mode_operator_b2: "Operator がクラスタ内で guardrail.ValidateBundle・--allowed-proxy-images・--max-active-slices を再検証します。",
      mode_operator_b3: "デュアル CA TLS 自動ローテーション（または cert-manager ClusterIssuer 委譲）と DeleteStalled 自動再試行を行います。",
      mode_operator_badge: "クラスタ内 guardrail 再検証",
      svg_cluster_label: "共有マルチテナント ステージングクラスタ (K8s >= 1.30)",
      svg_legend_ctrl: "ApplySet / Operator 制御",
      svg_legend_shared: "標準 Deployment / Service",
      svg_isolation_group: "別 GVK（相互 watch なし）",
      svg_isolation_shard: "preview-id ラベル境界",
      svg_isolation_operator: "GVK / ラベル境界（強制）",
      svg_shared_arrow_label: "標準 Deploy / Service",
      svg_shared_title: "複製しない共有ステージング基盤",
      svg_shared_col1: "接頭辞・ラベル境界",
      svg_shared_col3: "実運用の Admission 規約",
      pipe_1_t: "書き換え・再生成",
      pipe_1_d: "Go AST + controller-gen（または manifest-only）",
      pipe_2_t: "DiffAudit",
      pipe_2_d: "逆正規化 byte-for-byte 検査",
      pipe_3_t: "Guardrails",
      pipe_3_d: "RBAC・Webhook・CRD・PSA",
      pipe_4_t: "ResidualAudit",
      pipe_4_d: "元 API Group 残留ゼロ検査",
      pipe_5_t: "ApplySet & 撤去",
      pipe_5_d: "KEP-3659 prune + 7 段階削除",
      feat_kicker: "機能",
      feat_title: "実運用のマルチテナント Operator ワークフロー向け設計",
      feat_desc: "単一の Kubebuilder リポジトリからプラットフォーム全体のゼロトラスト CI まで段階的に導入できます。",
      f1_t: "複数 CRD・複数 Group・manifest-only",
      f1_d: "複数 CRD・CRD ごとの API Group（crds[].group）・Kustomize オーバーレイ・rewriteStrategy: manifest-only（--manifest-source）を apislice.yaml（JSON Schema 検証付き）で宣言でき、apislice init で生成できます。",
      f2_t: "プロダクション Go コード無変更",
      f2_d: "サイドカー不要の --mode=group に加え、PSA restricted 準拠の apislice-apiproxy ネイティブサイドカーと staging 限定 inject-proxy で無改造 sharding が可能です。",
      f3_t: "Conversion Webhook と CA 自動配線",
      f3_d: "spec.conversion.webhook を as-<id>-system とスライス専用 CA へ配線し、wait で全 API バージョンを疎通確認、DeleteStalled 中も backend を維持します。",
      f4_t: "KEP-3659 ApplySet と安全な Prune",
      f4_d: "標準 ApplySet の親・メンバーラベルで所有資源を追跡し、不要になったテナント Namespace を自動削除しつつ、ライブ CR 残存時は拒否します。",
      f5_t: "7 段階撤去と GC CronJob",
      f5_d: "finalizer と動的ランタイム Namespace の完了後に Webhook・Workload・CRD を撤去。期限切れや停止スライスを Prometheus メトリクスと Webhook 通知付きで回収します。",
      f6_t: "PreviewSlice Operator",
      f6_d: "低権限 Role で PreviewSlice CR + gzip 済み BundleConfigMap のみを投入。Operator が guardrail 再検証・--allowed-extra-resources（:readonly、secrets は絶対禁止）・プロキシ許可リスト・上限クォータ・デュアル CA ローテーションを管理します。",
      proof_bar_text: "全 PR で分離した kind クラスタ上の 12 個の E2E 証明を自動実行しています（複数 CRD オーバーレイ、Conversion Webhook、vanilla-operator 無改造 sharding、manifest-only 複数 Group + transform-cr + Read-Only RBAC、ゼロトラスト拒否検証を含む）。",
      proof_bar_link: "Proof #1〜#12 を読む →",
      qs_kicker: "クイックスタート",
      qs_title: "基盤を一度だけ入れ、あとは PR ごとに起動",
      qs_desc: "共有ステージングクラスタ（Kubernetes >= 1.30）へプラットフォーム基盤をインストールし、CLI または再利用可能 GitHub Actions からプレビューを実行します。",
      qs_helm_note: "5 種のプラットフォーム VAP、apislice-operator、GC CronJob、低権限 CI submitter RBAC を GHCR OCI から一括導入します。",
      qs_kustomize_note: "本番向け統合 Kustomize スタックです（staging デモ資源・重複オブジェクトなし）。",
      qs_cli_note: "apislice.yaml 生成、doctor 前提診断、diff オフライン確認、apply / wait / delete の基本フロー。",
      qs_gha_note: "SHA-256 検証付きバイナリ取得・分離 kubeconfig・Step Summary・sticky PR コメント更新を同梱した再利用可能 workflow_call。",
      qs_footnote: "<strong>安全設計:</strong> クラスタ操作系の全コマンドは明示的な <code>--kubeconfig</code> と <code>--context</code> を受け取り、<code>~/.kube/config</code> を一切書き換えません。<code>make e2e</code> も分離した <code>kind</code> クラスタで実行されます。",
      btn_copy: "コピー",
      btn_copied: "コピー済",
      sec_kicker: "多層防御",
      sec_title: "5 種のプラットフォーム ValidatingAdmissionPolicy",
      sec_desc: "CI から YAML を送る前の静的 guardrail に加え、Fail-closed の Admission Policy で API Server 内のテナント境界と状態保護を強制します。",
      vap_col_name: "ポリシー名",
      vap_col_scope: "対象リソース・操作",
      vap_col_rule: "強制ルール",
      vap_col_mode: "Failure Policy",
      vap_1: "main や他スライスの Namespace への apislice.sh05.dev/preview-id ラベルなりすましを拒否します。",
      vap_2: "スライス Controller の Namespace 変更を自身の as-<id>-* 接頭辞配下（-system 除外）に限定します。",
      vap_3: "全 Namespaced リソースおよびサブリソースの変更を一致する preview-id Namespace 内に閉じ込め、-system では events / leases のみ許可します。",
      vap_4: "apislice-platform の DELETE を managed-by=apislice または created-by=preview-controller ラベル付き所有資源のみに制限します。",
      vap_5: "apislice-* PreviewRecord ConfigMap の改ざんを防止し、apislice-bundle-* の投入のみ許可します。",
      ctrl_prov: "actions/attest@v4 SLSA + SBOM",
      ctrl_static: "CodeQL (Go, Actions) · OpenSSF Scorecard",
      ctrl_vuln: "govulncheck (3 モジュール) · Trivy fs/image",
      ctrl_runtime: "distroless:nonroot (65532) · PSA restricted",
      nongoal_title: "明示的な非対象: 未信頼 PR コードのサンドボックスではありません",
      nongoal_desc: "共有クラスタ上の API Group 分離は信頼できる社内開発チーム向けです。外部フォーク PR の未信頼バイナリは共有クラスタで実行しないでください。なお Kubernetes は VAP 自体の自己評価をスキップするため、VAP の削除保護は RBAC で担保しています。",
      sec_cta: "脅威モデル（T1〜T13）を読む",
      cli_kicker: "CLI リファレンス",
      cli_title: "17 個の組み合わせ可能なサブコマンド",
      cli_desc: "カテゴリやキーワードで絞り込めます。クラスタ操作系の全コマンドは --kubeconfig・--context・--platform-namespace を明示指定できます。",
      cat_all: "すべて",
      cat_lifecycle: "ライフサイクル",
      cat_inspect: "確認・運用",
      cat_proxy: "無改造プロキシ",
      cat_setup: "初期設定",
      cli_filter_ph: "コマンドやフラグを検索...",
      cli_col_cmd: "コマンド",
      cli_col_purpose: "用途",
      cli_col_flags: "主なフラグ",
      cmd_render: "オフラインでのモード判定・書き換え（go-ast / manifest-only）・二重監査・guardrail 検査・ApplySet 出力",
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
      cmd_transform_cr: "複数ドキュメント CR YAML をオフラインで apiVersion 書き換え / shard ラベル付与（Namespace 接頭辞/マップ対応）",
      cmd_completion: "bash / zsh / fish 向けシェル補完スクリプトを生成",
      cmd_version: "ビルド時の version・commit・date・Go ランタイムバージョンを表示",
      docs_kicker: "ドキュメント",
      docs_title: "導入ガイド・スキーマ・運用アセット",
      docs_desc: "すべての独立ドキュメントは日英バイリンガルで管理し、CI のドリフト検査で整合性を維持しています。",
      doc_onb_t: "5 分導入ガイド",
      doc_onb_d: "既存の Kubebuilder / Operator SDK リポジトリへ API Group 分離を導入する手順。",
      doc_tm_t: "脅威モデル（T1〜T13）",
      doc_tm_d: "信頼境界、13 個の攻撃シナリオ、VAP 防御範囲、本番緩和策の解説。",
      doc_readme_t: "アーキテクチャ詳細リファレンス",
      doc_readme_d: "KEP-3659 ApplySet 仕様、E2E Proof #1〜#12、CI 連携詳細。",
      doc_guide_t: "リポジトリの歩き方・コードの読み方",
      doc_guide_d: "Mermaid フロー図、15 パッケージマップ、v0.1.0 リリース前 8 つのレビュー急所。",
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
      isolationKey: "svg_isolation_group",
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
        ciStroke: "var(--svg-stroke)",
        ciArrowOpacity: "0.35"
      }
    },
    shard: {
      titleKey: "mode_shard_title",
      descKey: "mode_shard_desc",
      bullets: ["mode_shard_b1", "mode_shard_b2", "mode_shard_b3"],
      badgeKey: "mode_shard_badge",
      isolationKey: "svg_isolation_shard",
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
        ciStroke: "var(--svg-stroke)",
        ciArrowOpacity: "0.35"
      }
    },
    operator: {
      titleKey: "mode_operator_title",
      descKey: "mode_operator_desc",
      bullets: ["mode_operator_b1", "mode_operator_b2", "mode_operator_b3"],
      badgeKey: "mode_operator_badge",
      isolationKey: "svg_isolation_operator",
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
        ciStroke: "var(--svg-accent)",
        ciArrowOpacity: "1"
      }
    }
  };

  var currentLang = "en";
  var currentArchMode = "group";
  var currentCliCat = "all";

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

  function applyTranslations(lang, syncUrl) {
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

    document.querySelectorAll("[data-path-en]").forEach(function (el) {
      var targetPath = currentLang === "ja" ? el.getAttribute("data-path-ja") : el.getAttribute("data-path-en");
      if (targetPath) {
        el.textContent = targetPath;
      }
    });

    document.querySelectorAll(".lang-btn").forEach(function (btn) {
      btn.setAttribute("aria-pressed", btn.getAttribute("data-lang") === currentLang ? "true" : "false");
    });

    setArchMode(currentArchMode);
    updateCliFilter();

    if (syncUrl && window.history && window.history.replaceState) {
      var url = new URL(window.location.href);
      if (url.searchParams.has("lang")) {
        url.searchParams.set("lang", currentLang);
        window.history.replaceState(null, "", url.toString());
      }
    }

    try {
      window.localStorage.setItem("apislice-lang", currentLang);
    } catch (_err) {
      // Ignore storage failures.
    }
  }

  function applyTheme(theme) {
    var next = theme === "dark" ? "dark" : "light";
    document.documentElement.setAttribute("data-theme", next);
    var sun = document.getElementById("theme-icon-sun");
    var moon = document.getElementById("theme-icon-moon");
    if (sun && moon) {
      sun.hidden = next === "light";
      moon.hidden = next !== "light";
    }
    var metaTheme = document.querySelector('meta[name="theme-color"]');
    if (metaTheme) {
      metaTheme.setAttribute("content", next === "dark" ? "#0c0e12" : "#fafaf8");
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
    if (window.matchMedia && window.matchMedia("(prefers-color-scheme: dark)").matches) {
      return "dark";
    }
    return "light";
  }

  function setArchMode(mode) {
    if (!Object.prototype.hasOwnProperty.call(ARCH_DIAGRAM_STATE, mode)) {
      return;
    }
    currentArchMode = mode;
    var cfg = ARCH_DIAGRAM_STATE[mode];
    var dict = TRANSLATIONS[currentLang];

    document.querySelectorAll("[data-arch-mode]").forEach(function (btn) {
      var active = btn.getAttribute("data-arch-mode") === mode;
      btn.setAttribute("aria-selected", active ? "true" : "false");
      btn.setAttribute("tabindex", active ? "0" : "-1");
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
      "svg-arrow-label": cfg.svg.arrowLabel,
      "svg-isolation-label": dict[cfg.isolationKey],
      "svg-shared-arrow-label": dict.svg_shared_arrow_label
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
    var ciArrow = document.getElementById("svg-ci-arrow");
    if (ciArrow) {
      ciArrow.setAttribute("opacity", cfg.svg.ciArrowOpacity);
      ciArrow.setAttribute("stroke", mode === "operator" ? "var(--svg-accent)" : "var(--svg-stroke)");
    }
    var platformBox = document.getElementById("svg-platform");
    var sliceBox = document.getElementById("svg-slice");
    if (platformBox && sliceBox) {
      platformBox.setAttribute("stroke", "var(--svg-accent)");
      sliceBox.setAttribute("stroke", mode === "operator" ? "var(--svg-accent)" : "var(--svg-ok)");
    }
  }

  function setupTabGroup(tabSelector, paneSelector, onActivate) {
    var tabs = Array.prototype.slice.call(document.querySelectorAll(tabSelector));
    var panes = paneSelector ? Array.prototype.slice.call(document.querySelectorAll(paneSelector)) : [];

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
      if (onActivate) {
        onActivate(targetTab);
      }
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
      var cat = row.getAttribute("data-category") || "";
      var catOk = currentCliCat === "all" || cat === currentCliCat;
      var textOk = q === "" || (row.textContent || "").toLowerCase().indexOf(q) !== -1;
      var match = catOk && textOk;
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

  function setupScrollSpy() {
    if (!("IntersectionObserver" in window)) {
      return;
    }
    var navLinks = Array.prototype.slice.call(document.querySelectorAll('.nav-links a[href^="#"]'));
    var sections = navLinks.map(function (link) {
      var id = link.getAttribute("href").slice(1);
      return document.getElementById(id);
    }).filter(Boolean);
    if (sections.length === 0) {
      return;
    }

    var observer = new IntersectionObserver(function (entries) {
      entries.forEach(function (entry) {
        if (!entry.isIntersecting) {
          return;
        }
        var targetHref = "#" + entry.target.id;
        navLinks.forEach(function (link) {
          if (link.getAttribute("href") === targetHref) {
            link.setAttribute("aria-current", "location");
          } else {
            link.removeAttribute("aria-current");
          }
        });
      });
    }, { rootMargin: "-25% 0px -65% 0px", threshold: 0 });

    sections.forEach(function (sec) {
      observer.observe(sec);
    });
  }

  function setupMobileDrawer() {
    var toggle = document.getElementById("menu-toggle");
    var drawer = document.getElementById("mobile-drawer");
    if (!toggle || !drawer) {
      return;
    }
    var closeDrawer = function () {
      drawer.classList.remove("open");
      toggle.setAttribute("aria-expanded", "false");
    };
    toggle.addEventListener("click", function () {
      var open = drawer.classList.toggle("open");
      toggle.setAttribute("aria-expanded", open ? "true" : "false");
    });
    drawer.querySelectorAll("a").forEach(function (a) {
      a.addEventListener("click", closeDrawer);
    });
    document.addEventListener("keydown", function (ev) {
      if (ev.key === "Escape" && drawer.classList.contains("open")) {
        closeDrawer();
        toggle.focus();
      }
    });
  }

  document.addEventListener("DOMContentLoaded", function () {
    document.querySelectorAll(".lang-btn").forEach(function (btn) {
      btn.addEventListener("click", function () {
        applyTranslations(btn.getAttribute("data-lang"), true);
      });
    });

    var themeBtn = document.getElementById("theme-toggle");
    if (themeBtn) {
      themeBtn.addEventListener("click", function () {
        var cur = document.documentElement.getAttribute("data-theme") || "light";
        applyTheme(cur === "dark" ? "light" : "dark");
      });
    }

    document.querySelectorAll("[data-cli-cat]").forEach(function (btn) {
      btn.addEventListener("click", function () {
        currentCliCat = btn.getAttribute("data-cli-cat") || "all";
        document.querySelectorAll("[data-cli-cat]").forEach(function (b) {
          b.setAttribute("aria-pressed", b === btn ? "true" : "false");
        });
        updateCliFilter();
      });
    });

    var filterInput = document.getElementById("cli-filter");
    if (filterInput) {
      filterInput.addEventListener("input", updateCliFilter);
    }

    setupTabGroup(".console-tab", ".console-pane");
    setupTabGroup("[data-arch-mode]", null, function (tab) {
      setArchMode(tab.getAttribute("data-arch-mode"));
    });
    setupTabGroup(".qs-tab", ".qs-pane");
    setupCopyButtons();
    setupScrollSpy();
    setupMobileDrawer();
    applyTheme(detectInitialTheme());
    applyTranslations(detectInitialLang(), false);
  });
}());
