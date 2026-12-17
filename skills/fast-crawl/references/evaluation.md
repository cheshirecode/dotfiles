# Engine evaluation — 2026-09-29

Measured on one machine: macOS 26.2 (Darwin 25.2.0), Apple Silicon (arm64),
home network. All numbers are wall-clock seconds and include network time.
They rank the engines on this machine on this day. They are not limits, and
a different network or site set can change the order. Re-run
`bin/crawl-bench.py` before you rely on a number.

Versions: lightpanda 0.4.1, crw (fastCRW) 0.36.0, crawl4ai 0.9.4 with
Playwright Chrome Headless Shell 153.

The installer now pins crw 0.37.1. Re-checked on 2026-09-30: the same hits
(6/6 mixed, 5/5 static) and links (0.95 and 0.94 absolute). In seven
alternating runs of the static set, 0.37.1 took a median 0.42 s and 0.36.0
took 0.44 s. The JS-page escalation still costs about 20 s. The new
"solver tier" is off by default (`renderer.cloak_after_egress`), so a local
install does not use it.

See the [original benchmark tables](https://github.com/cheshirecode/dotfiles/blob/b0cf240d9341cbf77a4feb63243cea093bcd78ff/skills/fast-crawl/references/evaluation.md#benchmark)
for timings and measurement conditions.

## Decision

- **Default order: lightpanda, crw, crawl4ai.** lightpanda read every page,
  including the JS page, with absolute links, in the lowest batch time on the
  mixed set. Four processes per batch was near the best measured result; 8
  added little.
- **crw is second.** It is fastest on pages known to be static, and its `map`
  is the fastest way to list a site's URLs. Force it with `--engine crw` for a
  static site where short main-content text is the goal.
- **crawl4ai is last and opt-in.** It is a real Chromium, so it is the
  fallback when lightpanda's DOM does not support a page. It costs 1.1 GB, a
  2–3 s browser start, and one quality defect below.

## Defects found while measuring

Each one returned exit 0.

1. **crawl4ai returns `arun_many` results in finish order.** Pairing rows by
   position gave the quotes URL the Python docs page. `fcrawl.py` pairs by
   URL; `test_unordered_arun_many_rows_are_paired_by_url` covers it.
2. **crawl4ai joins words split across `<span>` elements.** On example.com it
   printed "Thisdomainisforuse…". The bench marker "documentation examples"
   misses there for that reason.
3. **`crw scrape --js` with `CRW_CDP_URL=http://127.0.0.1:9333`** (a running
   `lightpanda serve`) returned in 0.45 s with none of the JS content. The
   same endpoint as `ws://…` worked but took 9.1 s.
4. **A title-only marker scores the wrong thing.** example.com has "Example
   Domain" only in `<title>`, and a script replaces its body. crw prints the
   title as a heading and scored a hit; the others did not print it. The
   marker now uses body text.
5. **lightpanda escapes `-` in markdown** (`marker-from-js` became
   `marker\-from\-js`), so a hyphenated marker misses.
6. **A bot-wall page passed the thin check.** A later live check on a
   Cloudflare-fronted landing page: lightpanda returned a 438-char challenge
   page, so auto mode never tried crw, which read the real page (10252
   chars). `fcrawl.py` now detects the challenge phrases.
7. **One slow page failed its whole lightpanda chunk.** The chunk had one
   subprocess deadline. A fast page and a 6 s page in one chunk with
   `--timeout 3` both came back `timeout`. `fcrawl.py` now passes the
   per-page `--http-timeout` to lightpanda.

## Not measured

- Sites behind bot protection, logins or consent walls. Use browser-use.
- crw's own crawl with `--js`, and crw's server mode (`crw serve`).
- lightpanda `--strip-mode clutter` (reader-mode extraction) against crw's
  main-content output.
- Linux. The installer pins Linux assets, but no Linux run was made here.
