# Claude Code writes bash; give its shells bash glob/split semantics.
# (2,351 "no matches found" failures across 226 session transcripts, 2026-12)
if [[ -n "$CLAUDECODE" ]]; then
  setopt NO_NOMATCH SH_WORD_SPLIT
fi
