"use strict";

/* fleet serve read-only dashboard (ADR-0020 Phase 1).
 * DOM-safe: every dynamic value is rendered via textContent only.
 * Zero inline JS/CSS; connects to same-origin SSE only. */

(function () {
  var state = {
    snapshot: null,
    swimlane: "all",
    connected: false,
  };

  function el(tag, className, text) {
    var node = document.createElement(tag);
    if (className) node.className = className;
    if (text !== undefined && text !== null) node.textContent = String(text);
    return node;
  }

  function byId(id) { return document.getElementById(id); }

  function setBadge(node, value) {
    node.textContent = value || "unknown";
    node.className = "state-badge " + (value || "unknown");
  }

  function fmtPct(fraction) {
    if (typeof fraction !== "number" || isNaN(fraction)) return "—";
    return Math.round(fraction * 100) + "%";
  }

  function fmtTime(value) {
    if (!value) return "";
    var d = new Date(value);
    if (isNaN(d.getTime())) return "";
    return d.toLocaleTimeString();
  }

  function meter(labelText, value, cap, hasValue) {
    var wrap = el("div", "meter-row");
    var label = el("div", "meter-label", labelText);
    var bar = el("div", "meter");
    var fill = el("div", "fill");
    if (hasValue && cap > 0) {
      var pct = Math.max(0, Math.min(100, (value / cap) * 100));
      fill.style.width = pct.toFixed(1) + "%";
      if (pct >= 85) fill.className = "fill low";
      else if (pct >= 60) fill.className = "fill mid";
    } else {
      fill.style.width = "0%";
    }
    bar.appendChild(fill);
    wrap.appendChild(label);
    wrap.appendChild(bar);
    return wrap;
  }

  function renderQuotaBuckets(quota) {
    var host = byId("quota-buckets");
    host.textContent = "";
    if (!quota || !Array.isArray(quota.buckets)) return;
    quota.buckets.forEach(function (b) {
      var box = el("div", "quota-bucket");
      var head = el("div", "bucket-head");
      head.appendChild(el("span", null, b.name || b.id || "bucket"));
      head.appendChild(el("span", null, fmtPct(b.remaining_fraction)));
      var bar = el("div", "meter");
      var fill = el("div", "fill");
      var pct = (typeof b.remaining_fraction === "number" ? b.remaining_fraction : 0) * 100;
      fill.style.width = Math.max(0, Math.min(100, pct)).toFixed(1) + "%";
      if (pct <= 10) fill.className = "fill low";
      else if (pct <= 15) fill.className = "fill mid";
      bar.appendChild(fill);
      box.appendChild(head);
      box.appendChild(bar);
      if (b.reset_time) {
        box.appendChild(el("div", "bucket-head", "resets " + fmtTime(b.reset_time)));
      }
      host.appendChild(box);
    });
  }

  function keeperBadges(session) {
    var frag = document.createDocumentFragment();
    var k = session.keeper || {};
    if (k.storm_stopped) frag.appendChild(el("span", "badge storm", "storm-stopped"));
    if (session.telemetry && session.telemetry.needs_cycle) {
      var reason = session.telemetry.reason || "cycle";
      frag.appendChild(el("span", "badge blocked", "needs-cycle: " + reason));
    }
    if (k.busy_until) {
      var busyText = "busy";
      if (k.busy_reason) busyText += ": " + k.busy_reason;
      frag.appendChild(el("span", "badge hold", busyText));
    }
    if (k.backoff_step > 0) frag.appendChild(el("span", "badge hold", "backoff " + k.backoff_step));
    if (k.stop_reasons && k.stop_reasons.length) {
      frag.appendChild(el("span", "badge hold", "hold: " + k.stop_reasons.join(", ")));
    }
    if (k.ready_flag) frag.appendChild(el("span", "badge ready", "ready"));
    if (k.ready_to_close) frag.appendChild(el("span", "badge ready", "ready-to-close"));
    if (session.mail && session.mail.unread > 0) {
      frag.appendChild(el("span", "badge", "mail " + session.mail.unread));
    }
    if (session.mail && session.mail.open_asks > 0) {
      frag.appendChild(el("span", "badge hold", "asks " + session.mail.open_asks));
    }
    return frag;
  }

  function renderSessions(sessions) {
    var host = byId("session-tree");
    host.textContent = "";
    if (!Array.isArray(sessions) || sessions.length === 0) {
      host.appendChild(el("div", "empty", "no live fleet sessions"));
      return;
    }
    sessions.forEach(function (s) {
      var row = el("div", "session-row");
      row.style.paddingLeft = (8 + (s.depth || 0) * 16) + "px";
      row.appendChild(el("span", "session-name", s.name || s.address || "?"));
      row.appendChild(el("span", "session-addr", s.address || ""));
      if (s.harness) row.appendChild(el("span", "badge", s.harness));
      if (s.lane) row.appendChild(el("span", "badge", s.lane));
      if (s.gen !== undefined && s.gen !== null && s.gen !== "") {
        row.appendChild(el("span", "badge", "gen " + s.gen));
      }
      if (s.lifecycle) row.appendChild(el("span", "badge", s.lifecycle));
      if (s.status) row.appendChild(el("span", "badge", s.status));
      var t = s.telemetry || {};
      var meters = el("div", "meters");
      meters.appendChild(meter("tokens", t.tokens || 0, t.threshold || 0, !!t.has_tokens));
      if (t.has_turns) meters.appendChild(meter("turns", t.turns || 0, t.turns_threshold || 0, t.has_turns));
      if (t.has_steps) meters.appendChild(meter("steps", t.steps || 0, t.steps_threshold || 0, t.has_steps));
      row.appendChild(meters);
      row.appendChild(keeperBadges(s));
      host.appendChild(row);
    });
  }

  function renderBoard(snap) {
    var board = snap.board || {};
    setBadge(byId("board-status"), board.state || "unknown");
    renderSwimlaneFilter(board);
    var kanban = byId("kanban");
    kanban.textContent = "";
    if (board.state !== "ok") {
      var detail = board.detail || "";
      var note = el("div", "empty", "board " + (board.state || "unknown") + (detail ? ": " + detail : ""));
      kanban.appendChild(note);
      return;
    }
    var columns = Array.isArray(board.columns) ? board.columns : [];
    var cards = Array.isArray(board.cards) ? board.cards : [];
    columns.forEach(function (col) {
      var colEl = el("div", "kanban-column");
      var count = cards.filter(function (c) { return c.column === col; }).length;
      var h = el("h3", null, col + " (" + count + ")");
      colEl.appendChild(h);
      cards.forEach(function (card) {
        if (card.column !== col) return;
        if (state.swimlane !== "all" && card.swimlane !== state.swimlane) return;
        colEl.appendChild(renderCard(card, sessionsByLineage(snap)));
      });
      kanban.appendChild(colEl);
    });
  }

  function sessionsByLineage(snap) {
    var map = {};
    (snap.sessions || []).forEach(function (s) {
      if (s.lineage) map[s.lineage] = s;
    });
    return map;
  }

  function renderCard(card, liveByLineage) {
    var cardEl = el("div", "kanban-card");
    cardEl.appendChild(el("div", "card-id", card.id || ""));
    cardEl.appendChild(el("div", "card-title", card.title || ""));
    var meta = el("div", "card-meta");
    var bits = [];
    if (card.priority) bits.push(card.priority);
    if (typeof card.impact === "number") bits.push("impact " + card.impact);
    if (card.owner_lineage) {
      bits.push(liveByLineage[card.owner_lineage] ? "owner ● " + card.owner_lineage : "owner " + card.owner_lineage);
    }
    meta.textContent = bits.join(" · ");
    cardEl.appendChild(meta);
    if (Array.isArray(card.depends_on) && card.depends_on.length) {
      var depBadge = el("span", card.deps_satisfied ? "badge ready" : "badge hold",
        card.deps_satisfied ? "deps ok" : "deps: " + card.depends_on.join(","));
      cardEl.appendChild(depBadge);
    }
    if (Array.isArray(card.blockers) && card.blockers.length) {
      cardEl.appendChild(el("span", "badge blocked", "blocked: " + card.blockers.join(",")));
    }
    if (card.adr_ref) cardEl.appendChild(el("span", "badge", card.adr_ref));
    return cardEl;
  }

  function renderSwimlaneFilter(board) {
    var host = byId("swimlane-filter");
    host.textContent = "";
    var lanes = Array.isArray(board.swimlanes) ? board.swimlanes : [];
    var allBtn = el("button", state.swimlane === "all" ? "active" : "", "all");
    allBtn.type = "button";
    allBtn.addEventListener("click", function () {
      state.swimlane = "all";
      renderBoard(state.snapshot || {});
    });
    host.appendChild(allBtn);
    lanes.forEach(function (lane) {
      var btn = el("button", state.swimlane === lane ? "active" : "", lane);
      btn.type = "button";
      btn.addEventListener("click", function () {
        state.swimlane = lane;
        renderBoard(state.snapshot || {});
      });
      host.appendChild(btn);
    });
  }

  function renderPending(pending) {
    var host = byId("pending-summary");
    if (!host) return;
    host.textContent = "";
    var p = pending || {};
    var row = el("div", "pending-row");
    var badge = el("span", "state-badge " + (p.state || "unknown"), p.state || "unknown");
    row.appendChild(badge);
    row.appendChild(el("span", "badge", "total " + (p.total || 0)));
    row.appendChild(el("span", "badge", "board " + (p.board_ready || 0)));
    row.appendChild(el("span", "badge", "starts " + (p.queued_starts || 0)));
    row.appendChild(el("span", "badge", "merges " + (p.queued_merges || 0)));
    if (p.reason) row.appendChild(el("span", "value", p.reason));
    host.appendChild(row);
    if (Array.isArray(p.errors) && p.errors.length) {
      p.errors.forEach(function (errText) {
        host.appendChild(el("div", "empty", String(errText)));
      });
    }
  }

  function renderHealth(snap) {
    byId("build-id").textContent = snap.build_id || "dev";
    var station = snap.station || {};
    setBadge(byId("station-state"), station.state || "unknown");
    var stationDetail = [];
    if (station.pid) stationDetail.push("pid " + station.pid);
    if (typeof station.peers === "number") stationDetail.push(station.peers + " peers");
    if (station.build_mismatch) stationDetail.push("build skew");
    byId("station-detail").textContent = stationDetail.join(" · ");
    var hb = snap.station_heartbeat || {};
    var hbState = byId("heartbeat-state");
    if (hbState) setBadge(hbState, hb.state || "unknown");
    var hbDetailEl = byId("heartbeat-detail");
    if (hbDetailEl) {
      var hbDetail = [];
      if (typeof hb.age_ms === "number" && (hb.state === "ok" || hb.state === "stale")) {
        hbDetail.push(Math.max(0, Math.round(hb.age_ms / 1000)) + "s ago");
      }
      if (hb.detail) hbDetail.push(hb.detail);
      hbDetailEl.textContent = hbDetail.join(" · ");
    }
    var events = snap.event_source || {};
    setBadge(byId("event-state"), events.state || "unknown");
    var quota = snap.quota || {};
    setBadge(byId("quota-state"), quota.state || "unknown");
    var quotaDetail = [];
    if (typeof quota.gemini_min_fraction === "number" && quota.gemini_min_fraction > 0) {
      quotaDetail.push("min " + fmtPct(quota.gemini_min_fraction));
    }
    if (quota.source) quotaDetail.push(quota.source);
    byId("quota-detail").textContent = quotaDetail.join(" · ");
    renderQuotaBuckets(quota);
  }

  function renderSnapshot(snap) {
    if (!snap || typeof snap !== "object") return;
    state.snapshot = snap;
    renderHealth(snap);
    renderPending(snap.pending);
    renderSessions(snap.sessions);
    renderBoard(snap);
    var meta = byId("snapshot-meta");
    meta.textContent = "snapshot #" + (snap.seq || 0) + " · " + fmtTime(snap.generated_at);
  }

  function setConnected(connected) {
    state.connected = connected;
    var banner = byId("conn-banner");
    if (connected) banner.classList.add("hidden");
    else banner.classList.remove("hidden");
  }

  function connectEvents() {
    var source = new EventSource("/api/events");
    source.addEventListener("snapshot", function (ev) {
      setConnected(true);
      try {
        renderSnapshot(JSON.parse(ev.data));
      } catch (err) {
        /* malformed frame: skip and wait for the next one */
      }
    });
    source.onopen = function () { setConnected(true); };
    source.onerror = function () { setConnected(false); };
  }

  function loadInitial() {
    fetch("/api/snapshot").then(function (resp) {
      if (!resp.ok) throw new Error("snapshot http " + resp.status);
      return resp.json();
    }).then(function (snap) {
      setConnected(true);
      renderSnapshot(snap);
    }).catch(function () {
      /* SSE will deliver the first snapshot; stay in connecting state */
    });
  }

  loadInitial();
  connectEvents();
})();
