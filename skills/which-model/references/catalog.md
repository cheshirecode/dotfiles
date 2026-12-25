# Model catalog reference

Read this file when a request needs an exact model, current availability or pricing, billing impact, or environment/provider-specific routing.

## Environment and source

Cache an environment-specific model catalog because Antigravity (`agy`), Codex, Claude, Cursor, OpenCode, and unknown harnesses expose different models, tools, policies, and billing. `--env` selects the harness/session; `--provider` independently selects the catalog source and defaults to the resolved environment.

Without `--env`, `WHICH_MODEL_ENV` wins. Active session markers and bounded process ancestry outrank passive home/config/credential evidence such as `CODEX_HOME`, cwd config directories, or provider API keys.

Catalog paths:

- Omitted provider: `$XDG_CACHE_HOME/which-model/catalog.<env>.json`
- Explicit provider: `$XDG_CACHE_HOME/which-model/catalog.<env>.<provider>.json`
- Fallback root: `~/.cache/which-model/`
- Temporary/test root: `$WHICH_MODEL_CACHE_HOME/`

## Helper

Run `bin/model-catalog` from the skill root (the directory holding `SKILL.md`)
before recommending exact models:

```bash
bin/model-catalog --env auto --refresh-if-stale
bin/model-catalog --env agy --refresh-if-stale --task planning --top 3
bin/model-catalog --env opencode --refresh-if-stale --task routine_coding --top 3
bin/model-catalog --env opencode --provider openrouter --refresh-if-stale
bin/model-catalog --env agy --route --task "<task text>" [--lane <lane>] [--scorer rules|jev] [--jev-url <url>]
```

Fast routing mode (`--route`) skips catalog cache I/O and LLM calls. It returns
JSON with `harness`, `model`, `lane`, `task_class`, `scorer`, `confidence`, and
`reason` (plus `requested_scorer`, `fallback`, optional `fallback_reason`,
`subagent_alias`, and `subscription_bias`). The default `rules` scorer is a
deterministic keyword/feature scorer. `--scorer jev` calls a local
`feder-cr/jev` (jevos) System-One HTTP classifier with a strict 200 ms timeout
and falls back automatically to `rules` on any timeout, HTTP, or JSON error.

Refresh rules:

- Missing cache: build before answering.
- Less than three days old: use silently for routine routing.
- Three to five days old: use for rough routing; refresh before exact prices or material billing decisions.
- More than five days old: refresh first; if refresh fails, use it only with a stale warning.
- Age is measured from `data_as_of` (the date of the underlying data), not from when
  the cache file was written. Rebuilding a static snapshot or seed profile does not
  make it fresh, so `stale`/`very_stale` stay true until the source data itself moves.
- Always refresh for current/latest/live availability or pricing.

## Record and source requirements

Catalog records should include model id, provider, current-harness availability, known input/output price per million tokens, context window, max output, capabilities, caveats, confidence, and normalized `task_fit` tags.

| Environment | Source used on refresh |
|---|---|
| Antigravity (`agy`) | Offline reference snapshot of the Gemini lineup (`Gemini Carbon`, `Gemini Helium`, `Gemini Hydrogen`, `Gemini Neon`, `Orchestrator (Carbon)`, `Orchestrator (Neon)`) and `invoke_subagent` aliases (`flash_lite`, `flash`, `pro`, `inherit`), reviewed 2026-12-24. Covered by Gemini Pro subscription quota, so per-token prices and unverified context windows stay null. |
| Codex | The visible picker records in `CODEX_HOME/models_cache.json` (default `~/.codex`), dated by `fetched_at`. The running Codex client maintains this cache. To refresh it without a model session, run `codex debug models`: it rewrites the cache and prints the catalog (measured with `codex-cli 0.177.4` on 2026-12-14). If the cache is missing, the helper uses a dated shortlist from the [OpenAI model index](https://developers.openai.com/api/docs/models). Codex billing and API billing vary. |
| Claude | The local Claude Code picker cache when there is one account cache, dated by `fetchedAt`. The public snapshot fills lifecycle, prices and limits and works without a picker cache. Its sources are the [Claude API reference](https://github.com/anthropics/skills/blob/main/skills/claude-api/shared/models.md) and [Claude pricing](https://platform.claude.com/docs/en/about-claude/pricing), reviewed 2026-12-14. Picker results and supplemental public records carry separate source dates. An injected Models API result still works. |
| Cursor | `cursor-agent --list-models` first. If it returns no models, read the editor's local `state.vscdb` (`availableDefaultModels2`). Use its file modification date as a proxy for the age of the stored state. The CLI and editor can offer different lists. |
| OpenCode | `opencode models --pure` lists configured routes without external plugins. [Models.dev](https://models.dev/api.json) supplies matching metadata and public candidates. A public candidate still requires provider configuration. |
| OpenRouter | The [public models API](https://openrouter.ai/api/v1/models), dated by retrieval. Account and route restrictions still apply. |
| Unknown | [Models.dev](https://models.dev/api.json) lists public candidates from major providers, including Anthropic, OpenAI, DeepSeek, Moonshot, Qwen, Z.AI, MiniMax and Xiaomi, plus OpenRouter and local/open-weight routes such as LM Studio. Confirm availability and hardware fit in the actual harness. |

The catalog output lists the source and its date. A public retrieval date
records when the listing was read. Native cache dates record when the client
fetched or stored its data. The Codex and Claude refresh paths read those caches
without launching a model session. To refresh an old picker cache, update it in
the harness and rerun the helper.

Prices apply to the route in the source. An OpenRouter or Models.dev price
does not establish a harness subscription cost, and zero token price on a local
route excludes hardware costs. Unverified prices and input or output limits
stay null. Claude Haiku 5.5 has two price tiers set by prompt length. Its
price fields hold the lower tier, for a prompt of 100K tokens or fewer, and its
caveat states both tiers.

`WHICH_MODEL_CATALOG_SOURCE` accepts an injected JSON list or provider payload.
Use it for a fresh account-specific list or a fixture. The helper does not need
an Anthropic API key. `WHICH_MODEL_OFFLINE=1` skips discovery and uses bundled
fallbacks if there is no injection. Static fallback dates record when their
sources or generic lane descriptions were reviewed. Rebuilding them preserves
that date. When a fallback offers only a generic lane, verify the model ID in
the harness before suggesting it.
