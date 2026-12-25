# zsh word splitting: the zsplit helper

zsh does not word-split unexpanded parameters by default. Unlike bash/sh,
`set -- $pair` with `pair="id name"` passes the whole string as ONE argument —
this hit a live session: a two-element `"fileId name"` string reached `gws`
concatenated and the call 404'd.

**Reach for `zsplit` in `.zshrc` whenever a string must become an argv array:**

```zsh
zsplit "$pair"
cmd "${reply[@]}"    # reply is a plain array, 1-indexed in zsh
```

`zsplit` uses the `${(z)…}` expansion flag rather than `read -rA`: it reuses
zsh's own word parser, so there is no stdin round-trip and no IFS/backslash
reinterpretation surprise. It handles the simple space-separated case
correctly (runs of spaces collapse; empty input yields an empty argv). It is
**not** a general shell-word tokenizer claim — quoted or exotic input keeps
zsh parser quirks, and no glob/parameter expansion is performed on the parts.

**Why `SH_WORD_SPLIT` stays off.** The zsh default is intentional: scripts
and interactive lines written for zsh rely on unquoted expansion not
splitting. A global `setopt SH_WORD_SPLIT` would silently change the behavior
of every one of them. Split explicitly at the point you need it with
`zsplit` (or a local `words=( ${(z)…} )`) instead.

Guard fixture: `tests/zsh/test_zsh_word_split.sh` — proves the two-element
split arrives intact (the 404 shape) and that no effective line in `.zshrc`
enables `SH_WORD_SPLIT`/`shwordsplit`.
