#!/usr/bin/env python3
"""Fixtures for model-catalog's arithmetic and freshness rules.

1516 lines shipped with no tests. These cover the two things the catalog is
trusted for and cannot be eyeballed: the price scaling, and the rule that
decides whether a cached catalog may be presented as current.

That freshness rule is stated three times in the source -- "Unknown age is
treated as stale, never as fresh", "a null stale_after reads as stale", "Data
of unknown age can never be shown as recent" -- and was implemented for three
of the four ways age can be unusable. Absent, null, and the UNKNOWN_DATA_AGE
sentinel all read as stale. A stamp that could not be parsed raised ValueError
out of is_stale() instead, so a damaged cache crashed the tool rather than
being treated as stale and rebuilt, and --refresh-if-stale could not recover
from it without deleting the file by hand.
"""

from __future__ import annotations

import importlib.machinery
import importlib.util
import pathlib
import contextlib
import io
import json
import os
import subprocess
from unittest import mock
import time
import tempfile
import unittest
from datetime import datetime, timezone

SCRIPT = pathlib.Path(__file__).resolve().parent.parent / "bin" / "model-catalog"


def load():
    loader = importlib.machinery.SourceFileLoader("model_catalog", str(SCRIPT))
    spec = importlib.util.spec_from_loader("model_catalog", loader)
    module = importlib.util.module_from_spec(spec)
    loader.exec_module(module)
    return module


mc = load()

PAST = "2020-01-01T00:00:00Z"
FUTURE = "2099-01-01T00:00:00Z"


class DiscoveryFailureTest(unittest.TestCase):
    def catalog_with(self, **probe_kwargs):
        stderr = io.StringIO()
        with mock.patch.dict(os.environ, {}, clear=True), \
                mock.patch.object(mc.subprocess, "run", **probe_kwargs), \
                mock.patch.object(mc, "models_dev_catalog", return_value=([], {"kind": "models.dev"})), \
                contextlib.redirect_stderr(stderr):
            result = mc.build_catalog("opencode", "opencode")
        return result, stderr.getvalue()

    def test_timeout_preserves_seed_fallback_and_diagnostic(self):
        result, stderr = self.catalog_with(side_effect=subprocess.TimeoutExpired(["opencode", "models"], 15))
        self.assertIn("timed out", result["sources"][0]["error"])
        self.assertIn("timed out", stderr)
        self.assertTrue(result["models"])
        self.assertEqual(result["sources"][-1]["kind"], "seed")

    def test_missing_cli_and_nonzero_exit_have_distinct_errors(self):
        cases = [(dict(side_effect=FileNotFoundError()), "not found"),
                 (dict(return_value=subprocess.CompletedProcess([], 7, "", "")), "exited 7")]
        for kwargs, expected in cases:
            with self.subTest(expected=expected):
                result, stderr = self.catalog_with(**kwargs)
                self.assertIn(expected, result["sources"][0]["error"])
                self.assertIn(expected, stderr)

    def test_empty_discovery_is_not_reported_as_failure(self):
        result, stderr = self.catalog_with(return_value=subprocess.CompletedProcess([], 0, "", ""))
        self.assertEqual(result["sources"][0]["status"], "empty")
        self.assertNotIn("error", result["sources"][0])
        self.assertEqual(stderr, "")

    def test_successful_discovery_retains_models_without_seed(self):
        result, stderr = self.catalog_with(return_value=subprocess.CompletedProcess([], 0, "fixture/model\n", ""))
        self.assertEqual([m["id"] for m in result["models"]], ["fixture/model"])
        self.assertEqual([s["kind"] for s in result["sources"]], ["opencode", "models.dev"])
        self.assertEqual(stderr, "")


class PriceTest(unittest.TestCase):
    def test_per_token_string_scales_to_per_million(self) -> None:
        # OpenRouter sends per-token USD as a string; a factor-of-1e6 slip here
        # is invisible in the output and wrong by six orders of magnitude.
        self.assertEqual(mc.price_per_mtok("0.000003"), 3.0)
        self.assertEqual(mc.price_per_mtok(3e-6), 3.0)
        self.assertEqual(mc.price_per_mtok("1e-6"), 1.0)

    def test_free_is_zero_not_missing(self) -> None:
        # 0.0 and None mean different things downstream; `if not price` would
        # collapse them.
        self.assertEqual(mc.price_per_mtok("0"), 0.0)
        self.assertIsNotNone(mc.price_per_mtok("0"))

    def test_negative_sentinel_is_unknown_not_a_negative_price(self) -> None:
        self.assertIsNone(mc.price_per_mtok("-1"))

    def test_unusable_input_is_none_never_a_number(self) -> None:
        for value in (None, "", "abc", [1], {}):
            with self.subTest(value):
                self.assertIsNone(mc.price_per_mtok(value))


class StalenessTest(unittest.TestCase):
    """Each case is one way age can be unusable. All must read as stale."""

    def test_expired_stamp_is_stale(self) -> None:
        self.assertTrue(mc.is_stale({"stale_after": PAST}))

    def test_future_stamp_is_fresh(self) -> None:
        # The control. Without it every assertion here is satisfied by an
        # is_stale() hard-wired to True, which would be the easiest possible
        # way to pass a fail-closed test suite.
        self.assertFalse(mc.is_stale({"stale_after": FUTURE}))
        self.assertFalse(mc.is_very_stale({"data_as_of": mc.now_iso()}))

    def test_absent_stamp_is_stale(self) -> None:
        self.assertTrue(mc.is_stale({}))
        self.assertTrue(mc.is_very_stale({}))

    def test_null_stamp_is_stale(self) -> None:
        self.assertTrue(mc.is_stale({"stale_after": None}))

    def test_unknown_sentinel_is_stale(self) -> None:
        self.assertTrue(mc.is_very_stale({"data_as_of": mc.UNKNOWN_DATA_AGE}))

    def test_corrupt_stamp_is_stale_and_does_not_raise(self) -> None:
        # Red against the pre-fix script: both of these raised ValueError.
        for junk in ("garbage", "2020-13-45", "not-a-date", "  "):
            with self.subTest(junk):
                self.assertTrue(mc.is_stale({"stale_after": junk}))
                self.assertTrue(mc.is_very_stale({"data_as_of": junk}))

    def test_non_string_stamp_is_stale_and_does_not_raise(self) -> None:
        for junk in (12345, [], {}, True):
            with self.subTest(junk):
                self.assertTrue(mc.is_stale({"stale_after": junk}))

    def test_date_only_stamp_is_accepted(self) -> None:
        # Docs snapshots carry a bare date; treating those as corrupt would
        # make every seeded catalog permanently stale.
        self.assertFalse(mc.is_stale({"stale_after": "2099-01-01"}))
        self.assertTrue(mc.is_stale({"stale_after": "2020-01-01"}))

    def test_very_stale_uses_data_age_not_file_age(self) -> None:
        # Rebuilding a static snapshot must not make the snapshot newer.
        old = {"data_as_of": PAST, "generated_at": mc.now_iso()}
        self.assertTrue(mc.is_very_stale(old))

    def test_very_stale_threshold_is_the_documented_one(self) -> None:
        # Straddle VERY_STALE_AFTER_SECONDS from both sides. A one-sided
        # assertion passes on a predicate stuck at either constant.
        def stamp(offset_seconds: float) -> str:
            moment = datetime.fromtimestamp(time.time() - offset_seconds, timezone.utc)
            return moment.replace(microsecond=0).isoformat().replace("+00:00", "Z")

        inside = stamp(mc.VERY_STALE_AFTER_SECONDS - 3600)
        outside = stamp(mc.VERY_STALE_AFTER_SECONDS + 3600)
        self.assertFalse(mc.is_very_stale({"data_as_of": inside}), inside)
        self.assertTrue(mc.is_very_stale({"data_as_of": outside}), outside)


class NativeCatalogTest(unittest.TestCase):
    def test_codex_preserves_picker_date_and_filters_hidden_models(self):
        with tempfile.TemporaryDirectory() as home:
            picker = pathlib.Path(home) / "models_cache.json"
            picker.write_text(json.dumps({
                "fetched_at": PAST,
                "models": [
                    {"slug": "fixture-visible", "visibility": "list", "context_window": 12345},
                    {"slug": "fixture-hidden", "visibility": "hide"},
                ],
            }))
            with mock.patch.dict(os.environ, {"CODEX_HOME": home}, clear=True):
                catalog = mc.build_catalog("codex", "codex")
                alternate = mc.build_catalog("unknown", "codex")
        self.assertEqual(catalog["data_as_of"], PAST)
        self.assertTrue(mc.is_stale(catalog))
        self.assertEqual([m["id"] for m in catalog["models"]], ["fixture-visible"])
        self.assertEqual(catalog["models"][0]["context_window"], 12345)
        self.assertEqual(catalog["models"][0]["availability"], "selectable_here")
        self.assertEqual(alternate["models"][0]["availability"], "requires_harness_check")
        self.assertIsNone(catalog["models"][0]["input_price_per_mtok"])

    def test_claude_picker_preserves_fetch_date_and_rejects_account_ambiguity(self):
        with tempfile.TemporaryDirectory() as home:
            picker = pathlib.Path(home) / "cache/model-catalog"
            picker.mkdir(parents=True)
            payload = json.dumps({
                "fetchedAt": 1577836800000,
                "catalog": {"surface": "cc", "config": {"models": [{"id": "claude-fixture"}]}},
            })
            (picker / "00000000-0000-0000-0000-000000000000-abcd-cc.json").write_text(payload)
            with mock.patch.dict(os.environ, {"CLAUDE_CONFIG_DIR": home}, clear=True):
                catalog = mc.build_catalog("claude", "claude")
                self.assertEqual(mc.parse_iso_or_none(catalog["data_as_of"]), mc.parse_iso_or_none(PAST))
                models = {m["id"]: m for m in catalog["models"]}
                self.assertEqual(models["claude-fixture"]["confidence"], "cached")
                self.assertEqual(models["claude-fable-5-2"]["availability"], "requires_harness_check")
                (picker / "00000000-0000-0000-0000-000000000001-abcd-cc.json").write_text(payload)
                self.assertEqual(mc.build_catalog("claude", "claude")["sources"][0]["status"], "ambiguous")

    def test_models_dev_enriches_configured_ids_and_preserves_zero_price(self):
        fixture = {"lmstudio": {"models": {"example/code": {
            "id": "example/code", "limit": {"context": 123456, "output": 10000},
            "cost": {"input": 0, "output": 0}, "open_weights": True,
            "modalities": {"input": ["text", "image"]}, "tool_call": True,
            "provider": {"api": "https://example.invalid/v1"},
        }}}}
        cli = subprocess.CompletedProcess([], 0, "lmstudio/example/code\n", "")
        with mock.patch.dict(os.environ, {}, clear=True), \
                mock.patch.object(mc.subprocess, "run", return_value=cli), \
                mock.patch.object(mc, "load_json_url", return_value=fixture):
            configured = mc.build_catalog("opencode", "opencode")["models"]
            public = mc.build_catalog("unknown", "auto")["models"]
        self.assertEqual(len(configured), 1)
        self.assertEqual(configured[0]["id"], "lmstudio/example/code")
        self.assertEqual(configured[0]["provider"], "lmstudio")
        self.assertEqual(configured[0]["availability"], "selectable_here")
        self.assertEqual(configured[0]["context_window"], 123456)
        self.assertEqual(configured[0]["input_price_per_mtok"], 0.0)
        self.assertTrue(configured[0]["open_weights"])
        self.assertIn("image_input", configured[0]["capabilities"])
        self.assertEqual(public[0]["availability"], "requires_harness_check")

    def test_cursor_uses_cli_list_and_keeps_limits_unknown(self):
        cli = subprocess.CompletedProcess([], 0, "Available models:\nfixture-code - Fixture Code\n", "")
        with mock.patch.dict(os.environ, {}, clear=True), \
                mock.patch.object(mc.subprocess, "run", return_value=cli), \
                mock.patch.object(mc, "load_cursor_catalog_payload") as editor:
            catalog = mc.build_catalog("cursor", "cursor")
        editor.assert_not_called()
        self.assertEqual(catalog["sources"][0]["kind"], "cursor-cli")
        self.assertEqual([m["id"] for m in catalog["models"]], ["fixture-code"])
        self.assertIsNone(catalog["models"][0]["context_window"])


class BundledCatalogTest(unittest.TestCase):
    def offline_claude(self):
        with mock.patch.dict(os.environ, {"WHICH_MODEL_OFFLINE": "1"}, clear=True):
            catalog = mc.build_catalog("claude", "claude")
        return {model["id"]: model for model in catalog["models"]}

    def test_claude_snapshot_lists_no_retired_lane(self):
        # Retired on the Claude API (models.md, read 2026-12-14). No Claude
        # product offers them, so the offline list must not carry them.
        models = self.offline_claude()
        retired = sorted(i for i, m in models.items() if m["lifecycle"] == "retired")
        self.assertEqual(retired, [])
        for model_id in ("claude-sonnet-4-5", "claude-opus-4-1", "claude-3-haiku-20240307"):
            self.assertNotIn(model_id, models)

    def test_claude_retired_id_in_an_injected_list_still_reads_retired(self):
        # The metadata rules stay after the snapshot rows go. Without them an
        # injected retired id would rank as a current lane.
        record = mc.from_anthropic([{"id": "claude-sonnet-4-5"}], "claude")[0]
        self.assertEqual(record["lifecycle"], "retired")
        self.assertEqual(record["availability"], "retired_unavailable")

    def test_claude_snapshot_lists_mythos_preview_as_deprecated_and_gated(self):
        model = self.offline_claude()["claude-mythos-preview"]
        self.assertEqual(model["lifecycle"], "deprecated")
        self.assertEqual(model["availability"], "requires_program_enrollment")

    def test_claude_prices_match_the_pricing_page(self):
        # Base input/output USD per MTok from ANTHROPIC_PRICING, read 2026-12-14.
        expected = {
            "claude-opus-4-7": (5.0, 25.0),
            "claude-opus-4-6": (5.0, 25.0),
            "claude-opus-4-5": (5.0, 25.0),
            "claude-haiku-4-5": (1.0, 5.0),
            "claude-haiku-5-5": (0.1, 0.5),
        }
        models = self.offline_claude()
        for model_id, prices in expected.items():
            with self.subTest(model=model_id):
                model = models[model_id]
                self.assertEqual(
                    (model["input_price_per_mtok"], model["output_price_per_mtok"]), prices
                )

    def test_haiku_5_5_caveat_states_both_price_tiers(self):
        caveats = " ".join(self.offline_claude()["claude-haiku-5-5"]["caveats"])
        self.assertIn("$0.10 / $0.50", caveats)
        self.assertIn("$0.50 / $2.50", caveats)

    def test_codex_astra_is_a_planning_lane(self):
        # gpt-6.3-astra is the OpenAI flagship; the name carries no other
        # frontier token, so a missing "astra" rule drops it from planning.
        tags = mc.infer_task_fit("gpt-6.3-astra", ["text", "code", "tools", "reasoning"])
        self.assertIn("planning", tags)
        self.assertIn("final_synthesis", tags)

    def test_offline_sources_have_recent_verification_dates(self):
        # Fix the clock to the latest catalog review day. The runtime staleness tests
        # cover an aging snapshot without making the offline suite date-sensitive.
        review_time = datetime(2026, 12, 24, 23, tzinfo=timezone.utc).timestamp()
        with mock.patch.dict(os.environ, {
            "WHICH_MODEL_OFFLINE": "1", "WHICH_MODEL_SKIP_OPENCODE_CLI": "1",
        }, clear=True), mock.patch.object(mc.time, "time", return_value=review_time):
            for env in sorted(mc.ENVS):
                with self.subTest(env=env):
                    provider = env if env in mc.PROVIDERS else "auto"
                    catalog = mc.build_catalog(env, provider)
                    stamp = mc.parse_iso_or_none(catalog["data_as_of"])
                    self.assertIsNotNone(stamp, f"{env} snapshot has no verification date")
                    age_days = (review_time - stamp) / 86400
                    self.assertTrue(
                        0 <= age_days <= 30,
                        f"{env} snapshot has an invalid or stale verification date: {catalog['data_as_of']}",
                    )
                    with mock.patch.object(mc.time, "time", return_value=review_time + 6 * 86400):
                        rebuilt = mc.build_catalog(env, provider)
                        self.assertEqual(rebuilt["data_as_of"], catalog["data_as_of"])
                        self.assertTrue(mc.is_stale(rebuilt), f"{env} refresh masked stale data")
                        self.assertTrue(mc.is_very_stale(rebuilt), f"{env} refresh masked very stale data")


class ParseIsoOrNoneTest(unittest.TestCase):
    def test_valid_stamps_parse(self) -> None:
        self.assertIsNotNone(mc.parse_iso_or_none(PAST))
        self.assertIsNotNone(mc.parse_iso_or_none("2020-01-01"))

    def test_unusable_stamps_are_none(self) -> None:
        for junk in ("garbage", "", "   ", None, 5, [], "2020-13-45"):
            with self.subTest(junk):
                self.assertIsNone(mc.parse_iso_or_none(junk))


class ContextWindowTest(unittest.TestCase):
    def test_k_context_tooltip_scales(self) -> None:
        self.assertEqual(mc.parse_cursor_context_window("200k context"), 200000)

    def test_explicit_context_window_is_read(self) -> None:
        self.assertEqual(
            mc.parse_cursor_context_window("128,000 context window"), 128000
        )

    def test_unrecognized_tooltip_is_none_not_a_guess(self) -> None:
        # A wrong context window silently misroutes a model choice; None
        # merely reports it as unknown.
        for value in (None, "", "no numbers here", "1M ctx"):
            with self.subTest(value):
                self.assertIsNone(mc.parse_cursor_context_window(value))


class CacheResilienceAndTtlTest(unittest.TestCase):
    """48h TTL, weird-cache auto-recovery, --bust-cache, and strict idempotency."""

    def test_default_ttl_is_48_hours(self) -> None:
        self.assertEqual(mc.STALE_AFTER_SECONDS, 2 * 24 * 60 * 60)

    def test_48h_ttl_boundary_fresh_at_47h_stale_at_49h(self) -> None:
        t0 = 1_760_000_000.0
        with mock.patch.dict(os.environ, {"WHICH_MODEL_OFFLINE": "1"}, clear=True), \
                mock.patch.object(mc.time, "time", return_value=t0):
            # Override payload produces a live data_as_of == now (t0)
            with tempfile.NamedTemporaryFile("w", suffix=".json", delete=False) as src:
                json.dump([{"id": "fixture-model", "display_name": "Fixture"}], src)
                src_path = src.name
            try:
                with mock.patch.dict(os.environ, {
                    "WHICH_MODEL_OFFLINE": "1",
                    "WHICH_MODEL_CATALOG_SOURCE": src_path,
                }, clear=True):
                    catalog = mc.build_catalog("agy", "agy")
            finally:
                os.unlink(src_path)
        with mock.patch.object(mc.time, "time", return_value=t0 + 47 * 3600):
            self.assertFalse(mc.is_stale(catalog))
        with mock.patch.object(mc.time, "time", return_value=t0 + 49 * 3600):
            self.assertTrue(mc.is_stale(catalog))

    def test_ttl_env_override_and_invalid_fallback(self) -> None:
        with mock.patch.dict(os.environ, {"WHICH_MODEL_CACHE_TTL_HOURS": "12"}, clear=True):
            self.assertEqual(mc.cache_ttl_seconds(), 12 * 3600)
        for bad in ("", "0", "-5", "abc", "nan", "inf"):
            with self.subTest(bad=bad), mock.patch.dict(
                os.environ, {"WHICH_MODEL_CACHE_TTL_HOURS": bad}, clear=True
            ):
                self.assertEqual(mc.cache_ttl_seconds(), 48 * 3600)

    def test_read_catalog_returns_none_for_weird_caches(self) -> None:
        weird_payloads = [
            ("truncated_json", "{broken"),
            ("list_json", "[]"),
            ("string_json", '"hello"'),
            ("number_json", "42"),
            ("wrong_schema", json.dumps({"schema_version": 999, "models": [{"id": "m"}]})),
            ("missing_models", json.dumps({"schema_version": mc.SCHEMA_VERSION})),
            ("non_list_models", json.dumps({"schema_version": mc.SCHEMA_VERSION, "models": {}})),
            ("empty_models", json.dumps({"schema_version": mc.SCHEMA_VERSION, "models": []})),
        ]
        with tempfile.TemporaryDirectory() as tmp:
            for name, raw in weird_payloads:
                with self.subTest(case=name):
                    path = pathlib.Path(tmp) / f"{name}.json"
                    path.write_text(raw, encoding="utf-8")
                    self.assertIsNone(mc.read_catalog(path))

    def test_cli_auto_heals_corrupt_cache(self) -> None:
        with tempfile.TemporaryDirectory() as cache:
            env = {**os.environ, "WHICH_MODEL_CACHE_HOME": cache, "WHICH_MODEL_OFFLINE": "1"}
            cache_file = pathlib.Path(cache) / "catalog.agy.json"
            cache_file.write_text("{broken", encoding="utf-8")
            proc = subprocess.run(
                [str(SCRIPT), "--env", "agy", "--refresh-if-stale"],
                env=env,
                capture_output=True,
                text=True,
                timeout=10,
            )
            self.assertEqual(proc.returncode, 0, proc.stderr)
            healed = json.loads(cache_file.read_text(encoding="utf-8"))
            self.assertEqual(healed["schema_version"], mc.SCHEMA_VERSION)
            self.assertTrue(healed["models"])

    def test_cli_bust_cache_and_idempotency(self) -> None:
        with tempfile.TemporaryDirectory() as cache:
            src_a = pathlib.Path(cache) / "source_a.json"
            src_b = pathlib.Path(cache) / "source_b.json"
            src_a.write_text(json.dumps([
                {"id": "model-alpha", "display_name": "Alpha"},
                {"id": "model-alpha", "display_name": "Alpha Dup"},
            ]), encoding="utf-8")
            src_b.write_text(json.dumps([
                {"id": "model-beta", "display_name": "Beta"},
            ]), encoding="utf-8")
            base_env = {
                **os.environ,
                "WHICH_MODEL_CACHE_HOME": cache,
                "WHICH_MODEL_OFFLINE": "1",
                "WHICH_MODEL_CATALOG_SOURCE": str(src_a),
            }
            cache_file = pathlib.Path(cache) / "catalog.agy.json"

            # Initial build
            first = subprocess.run(
                [str(SCRIPT), "--env", "agy", "--refresh-if-stale"],
                env=base_env,
                capture_output=True,
                text=True,
                timeout=10,
            )
            self.assertEqual(first.returncode, 0, first.stderr)
            stat_before = cache_file.stat()

            # Repeated --refresh-if-stale within 48h must be a zero-write no-op
            second = subprocess.run(
                [str(SCRIPT), "--env", "agy", "--refresh-if-stale"],
                env=base_env,
                capture_output=True,
                text=True,
                timeout=10,
            )
            self.assertEqual(second.returncode, 0, second.stderr)
            stat_after = cache_file.stat()
            self.assertEqual(stat_before.st_ino, stat_after.st_ino)
            self.assertEqual(stat_before.st_mtime_ns, stat_after.st_mtime_ns)
            self.assertEqual(first.stdout, second.stdout)

            # --bust-cache forces rebuild even when fresh
            bust_env = {**base_env, "WHICH_MODEL_CATALOG_SOURCE": str(src_b)}
            busted1 = subprocess.run(
                [str(SCRIPT), "--env", "agy", "--bust-cache"],
                env=bust_env,
                capture_output=True,
                text=True,
                timeout=10,
            )
            self.assertEqual(busted1.returncode, 0, busted1.stderr)
            models1 = json.loads(busted1.stdout)["catalog"]["models"]
            self.assertEqual([m["id"] for m in models1], ["model-beta"])

            # Repeated --bust-cache converges to identical normalized models with zero duplicates
            busted2 = subprocess.run(
                [str(SCRIPT), "--env", "agy", "--bust-cache"],
                env=base_env,
                capture_output=True,
                text=True,
                timeout=10,
            )
            busted3 = subprocess.run(
                [str(SCRIPT), "--env", "agy", "--bust-cache"],
                env=base_env,
                capture_output=True,
                text=True,
                timeout=10,
            )
            self.assertEqual(busted2.returncode, 0, busted2.stderr)
            self.assertEqual(busted3.returncode, 0, busted3.stderr)
            models2 = json.loads(busted2.stdout)["catalog"]["models"]
            models3 = json.loads(busted3.stdout)["catalog"]["models"]
            self.assertEqual(models2, models3)
            self.assertEqual([m["id"] for m in models2], ["model-alpha"])


if __name__ == "__main__":
    unittest.main()
