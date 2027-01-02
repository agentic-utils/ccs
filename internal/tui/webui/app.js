// ccs's web UI. Everything drawn here comes from the running ccs, already
// escaped into HTML by the server (webansi.go); keys go back to ccs as key
// presses, so each one does exactly what it does in the terminal.
"use strict";
(function () {
  const base = document.querySelector('meta[name="ccs-base"]').content;
  const csrf = document.querySelector('meta[name="ccs-csrf"]').content;
  // build: the ccs this page came from. ccs refuses another build's stream
  // (and 409s its posts) after an update restarts it, and the page reloads
  // to get the new script, at most once a build a minute, so a page that
  // keeps getting the old one stops with a message instead of looping.
  const build = document.querySelector('meta[name="ccs-build"]').content;
  function reloadForBuild(to, why) {
    if (es) { es.close(); es = null; }
    if (keepEditsForReload()) return;
    let tried = "";
    try { tried = sessionStorage.getItem("ccs-reload") || ""; } catch (_) {}
    const [want, at] = tried.split(" ");
    if (want === to && Date.now() - Number(at) < 60000) {
      conn.textContent = why + " (reloading didn't help: reload by hand)"; conn.className = "down";
      return;
    }
    try { sessionStorage.setItem("ccs-reload", to + " " + Date.now()); } catch (_) {}
    conn.textContent = "ccs was updated: reloading…"; conn.className = "down";
    location.reload();
  }
  const $ = (id) => document.getElementById(id);
  const top = $("top"), list = $("list"), head = $("head"), body = $("body"), bottom = $("bottom"), pin = $("pin");
  const jump = $("jump");
  const form = $("boxform"), box = $("box"), err = $("err"), modal = $("modal"), keys = $("keys"), conn = $("conn");
  let sel = "", es = null, chord = false, lastBody = "", draftT = 0;
  // boxBack: the box had the keys when ccs hid it (a question or a menu in
  // its tab). Hiding drops the browser's focus to the page, so without this
  // typing carried on into ccs's search once the box came back.
  let boxBack = false;
  // boxKeys: ccs's own box has the keys. The page doesn't draw that box (its
  // textarea is the one box), so typing meant for it goes to the textarea.
  // drafting: /draft posts still on their way, during which ccs's copy of
  // the draft is older than the textarea's.
  let waiting = false;
  let editedHere = false, boxKeys = false, drafting = 0;
  // The conversation's last lines only (ccs sends blines of them, bodyFrom
  // the count before), more asked for as it scrolls to the start of what it
  // has: a long session sent whole froze the page each time it changed.
  const bodyWant = 2000;
  let blines = bodyWant, bodyFrom = 0, asking = false;
  // toTop: Shift+↑ asked for the whole conversation, to show its start.
  let toTop = false;

  function post(path, data, type, draftDigest) {
    if (recovering) return Promise.reject(new Error("CCS has updated. Copy the drafts before reloading."));
    const headers = { "X-CCS-CSRF": csrf, "X-CCS-Build": build };
    if (draftDigest) headers["X-CCS-Draft"] = draftDigest;
    let payload = data;
    if (!type) { headers["Content-Type"] = "application/json"; payload = JSON.stringify(data); }
    else headers["Content-Type"] = type;
    return fetch(base + path, { method: "POST", headers, body: payload, credentials: "same-origin" }).then(async (r) => {
      if (r.status === 409) reloadForBuild("post", "ccs was updated");
      if (!r.ok) {
        if (path === "/send" && r.status === 422 && r.headers.get("Content-Type") === "application/json") {
          const reply = await r.json();
          const refusal = new Error(reply.error);
          refusal.draft = reply.draft;
          throw refusal;
        }
        const failure = new Error((await r.text()).trim() || r.statusText);
        failure.status = r.status;
        throw failure;
      }
      return r.status === 204 ? null : r.json();
    });
  }
  function showErr(e) { err.textContent = e ? String(e.message || e) : ""; }
  // Keys go one request at a time, in order (fetches can land out of order),
  // those pressed meanwhile batched into the next, at most 8 a request.
  const pending = [];
  let heldMouse = false, runOutput = false;
  let questionFocus = "", promptPg = false, sending = false, focus = "", prefix = "";
  // Move typing out of chat before waiting for a draft save or board
  // snapshot. Otherwise a fast Enter can submit the draft before the key.
  let openingTabs = null;
  function press(ks, ready = modal.hidden ? syncDraft() : null, activate) {
    // Ctrl+T Y also opens Needs you. Ctrl+X Y just copies the last reply.
    const boardKey = ks.find(k => k === "ctrl+o" || k === "ctrl+g" || k === "ctrl+y" || (k === "y" && chord === "T"));
    if (boardKey && modal.hidden && document.activeElement === box) {
      openingTabs = {sel, focus, key:boardKey};
      boxBack = true;
      box.blur();
    }
    if (uploads.has(sel) && ks.includes("enter") && modal.hidden && sections.hidden) {
      showErr("Image still uploading. Press Enter when it finishes.");
      return;
    }
    for (const key of ks) {
      pending.push({key, focus, after: prefix, ready, activate});
      prefix = focus && !prefix && (key === "ctrl+x" || key === "ctrl+t") ? key : "";
    }
    if (sending) return;
    sending = true;
    (function next() {
      if (!pending.length) { sending = false; return; }
      const {focus: seen, after, ready: saved, activate: row} = pending[0], batch = [];
      while (batch.length < 8 && (!row || !batch.length) && pending[0]?.activate === row && pending[0]?.focus === seen && pending[0].after === after && pending[0].ready === saved) batch.push(pending.shift().key);
      Promise.all([paneQueue, saved]).then(() => post("/key?" + sizes(), { keys: batch, focus: seen, after, reader, activate: row })).then(() => {
        showErr("");
        if (openingTabs && batch.includes(openingTabs.key)) {
          // Even a no-op key needs one fresh view to release the editor.
          openingTabs.sent = true;
          connect();
        }
      }, e => {
        if (openingTabs) {
          const same = openingTabs.sel === sel && openingTabs.focus === focus;
          openingTabs = null;
          boxBack = false;
          if (same && modal.hidden && !form.hidden) box.focus();
        }
        // A refused batch may have applied only a prefix. Continuing with
        // later edits or a confirmation could act on the wrong contents.
        if (pending.length) showErr((e.message || String(e)) + " Later keys stopped. Check the screen before continuing.");
        else showErr(e);
        pending.length = 0;
        chord = false;
        prefix = "";
      }).finally(next);
    })();
  }

  // One cell's width in pixels, measured in the page's own font.
  function cellW() {
    const probe = document.createElement("span");
    probe.className = "term"; probe.style.visibility = "hidden"; probe.textContent = "M".repeat(20);
    body.appendChild(probe);
    const w = probe.getBoundingClientRect().width / 20;
    probe.remove();
    return w || 8;
  }
  // The page's width in cells, so ccs draws at it rather than at its
  // terminal's: across the conversation pane (cols), which it wraps to, and
  // across the whole page (tcols), for the shared top line.
  // fitList sizes the list column to a whole number of cells, as near its
  // stylesheet width (400px, or 46vw on a narrow page) as fits, and returns
  // that number: ccs draws every list row exactly that wide, so rows and the
  // selection bar end at the divider whatever the browser's width or zoom.
  const rowChrome = 7; // a row's 3px bar border and 4px left padding (app.css)
  const divider = $("divider");
  let listCols = 0, dragging = false;
  divider.onpointerdown = e => {
    if (e.button !== 0) return;
    divider.setPointerCapture(e.pointerId);
    dragging = true;
    e.preventDefault();
  };
  divider.onpointermove = e => {
    if (!dragging) return;
    listCols = Math.max(20, Math.round((e.clientX - list.getBoundingClientRect().left - rowChrome) / cellW()));
    fitList();
  };
  divider.onpointerup = () => {
    if (!dragging) return;
    dragging = false;
    paneEvent({do:"resize", focus, col:fitList()});
  };
  divider.onpointercancel = () => { dragging = false; connect(); };
  divider.ondblclick = () => paneEvent({do:"resize", focus, col:0});
  function fitList() {
    list.style.width = "";
    const want = list.getBoundingClientRect().width;
    const extra = list.offsetWidth - list.clientWidth; // the divider and any scrollbar
    const cw = cellW();
    const n = Math.max(20, Math.min(120, tcols() - 21, listCols || Math.floor((want - extra - rowChrome) / cw)));
    list.style.width = (n * cw + rowChrome + extra) + "px";
    return n;
  }
  function cols() { return Math.max(20, Math.floor((body.clientWidth - 24) / cellW())); }
  function tcols() { return Math.max(40, Math.floor((top.clientWidth - 16) / cellW()) - 1); } // a cell spare: fonts round
  // The cell (line, column) a click landed on inside a .term element.
  function cellAt(el, e) {
    const r = el.getBoundingClientRect(), cs = getComputedStyle(el);
    const lh = parseFloat(cs.lineHeight) || 17.5;
    const x = e.clientX - r.left - (el.clientLeft || 0) - parseFloat(cs.paddingLeft) + el.scrollLeft;
    const y = e.clientY - r.top - (el.clientTop || 0) - parseFloat(cs.paddingTop) + el.scrollTop;
    return { line: Math.floor(y / lh), col: Math.floor(x / cellW()) };
  }
  let tabs = [];


  // Trackpads emit many fractional rows per frame. Keep the remainder
  // for this target only, and allow at most 20 posts/s even on loopback.
  let wheelTarget, wheelSend, wheelPixels = 0, wheelBusy = false;
  function wheelRows(e, target, send, linesPerStep = 1) {
    e.preventDefault();
    const line = parseFloat(getComputedStyle(body).lineHeight) || 17.5;
    if (target !== wheelTarget) {
      wheelTarget = target;
      wheelPixels = 0;
    }
    wheelSend = send;
    const unit = e.deltaMode === 1 ? line : e.deltaMode === 2 ? body.clientHeight : 1;
    wheelPixels = Math.max(-100 * line, Math.min(100 * line, wheelPixels + e.deltaY * unit / linesPerStep));
    if (wheelBusy) return;
    wheelBusy = true;
    async function flush() {
      const rows = Math.trunc(wheelPixels / line);
      if (!rows) { wheelBusy = false; return; }
      wheelPixels -= rows * line;
      try { await wheelSend(rows); }
      catch (err) { showErr(err); }
      finally { setTimeout(flush, 50); }
    }
    setTimeout(flush, 50);
  }

  function lines(el, ls) {
    const html = (ls || []).join("\n");
    if (el.dataset.html !== html) { el.innerHTML = html; el.dataset.html = html; }
  }

  // The pinned user message, as the terminal's previewWindow pins it: the
  // last one starting above the top row in view (two rows' grace, so one
  // just scrolling off isn't pinned over itself), drawn over that row.
  // Every line is exactly one row (--lh) and ccs wraps them to the pane, so
  // the top row's line is the scroll offset over the row height.
  let pins = [], pinAt = -1;
  let stamps = [], markers = [], hitCount = 0, needsList = false, steps = "";
  function firstAfter(rows, line, at) {
    let lo = 0, hi = rows.length;
    while (lo < hi) {
      const mid = (lo + hi) >>> 1;
      if (at(rows[mid]) <= line) lo = mid + 1;
      else hi = mid;
    }
    return lo;
  }
  function readingPosition(first, end) {
    const clock = head.querySelector("[data-when]");
    if (clock) {
      const stamp = stamps[firstAfter(stamps, first, x => x.at) - 1];
      const label = stamp?.when ? stamp.when + "  " : "";
      if (clock.textContent !== label) clock.textContent = label;
    }
    const counter = head.querySelector("[data-counter]");
    if (!counter) return;
    const at = x => Number(x.dataset.hit) - bodyFrom - 1;
    const visible = x => x && at(x) >= first && at(x) < end;
    let marker = currentMarker;
    if (!visible(marker)) marker = markers[firstAfter(markers, first - 1, at)];
    const label = visible(marker) ? "hit " + marker.dataset.index + "/" + hitCount :
      hitCount + (hitCount === 1 ? " hit" : " hits") + ", none in view";
    if (counter.textContent !== label) counter.textContent = label;
  }
  body.addEventListener("click", e => {
    const row = e.target.closest("[data-step]");
    if (row && steps && getSelection().isCollapsed) post("/fold", {id:sel, steps, step:Number(row.dataset.step)}).catch(showErr);
  });
  function pinRow() {
    // PR views keep the previous conversation for the return trip. A
    // scroll event from that hidden body must not pin a row over its tabs.
    if (!sections.hidden) { pin.hidden = true; pinAt = -1; return; }
    const cs = getComputedStyle(body), lh = parseFloat(cs.lineHeight) || 17.5;
    const first = Math.floor(Math.max(0, body.scrollTop - parseFloat(cs.paddingTop)) / lh);
    readingPosition(first, first + Math.ceil(body.clientHeight / lh));
    let p = null;
    for (const x of pins) { if (x.at < first + 2) p = x; else break; }
    if (!p || p.at >= first) { pin.hidden = true; pinAt = -1; return; }
    pin.style.top = body.offsetTop + "px";
    if (pin.dataset.html !== p.row) { pin.innerHTML = p.row; pin.dataset.html = p.row; }
    pin.hidden = false; pinAt = p.at;
  }
  body.addEventListener("scroll", pinRow, { passive: true });
  // The page scrolls the conversation itself, so it draws ccs's Jump to
  // bottom bar itself: over the pane's last row while scrolled back from
  // the newest message. A click or Shift+↓ goes there; Shift+↑ to the
  // oldest, the whole conversation fetched first.
  function jumpBar() {
    if (!sections.hidden) { jump.hidden = true; return; }
    const back = body.scrollHeight - body.scrollTop - body.clientHeight >= 40;
    jump.hidden = !back;
    // Back at the newest: the last lines are enough again (more meant every
    // change resent all of them).
    if (!back && blines !== bodyWant && !toTop && !asking) { blines = bodyWant; connect(); }
    if (back) jump.style.top = (body.offsetTop + body.clientHeight - jump.offsetHeight) + "px"; // measured once shown
  }
  function toEnd() { body.scrollTop = body.scrollHeight; jumpBar(); }
  function toStart() {
    if (bodyFrom > 0) { toTop = true; blines = 1 << 20; connect(); return; }
    body.scrollTop = 0; jumpBar();
  }
  body.addEventListener("scroll", jumpBar, { passive: true });
  jump.addEventListener("click", toEnd);
  body.addEventListener("scroll", () => {
    if (bodyFrom > 0 && !asking && body.scrollTop < body.clientHeight) { asking = true; blines *= 2; connect(); }
  }, { passive: true });
  pin.addEventListener("click", () => {
    if (pinAt < 0) return;
    const lh = parseFloat(getComputedStyle(body).lineHeight) || 17.5;
    body.scrollTop = pinAt * lh;
  });

  // The selected row, pinned at the list's edge while the wheel has
  // scrolled its own row off, as the terminal's listView pins it: the CSS
  // keeps it there (sticky to both edges), selPin says which edge, for the
  // dashed rule's side, and draws it as ccs draws its pin (no tree
  // connectors, which mean nothing away from its place). A sticky row's
  // offsetTop is where it's drawn, so its own place is where the row before
  // it ends.
  function selPlace(cur) {
    const prev = cur.previousElementSibling;
    const top = prev ? prev.offsetTop + prev.offsetHeight : parseFloat(getComputedStyle(list).paddingTop) || 0;
    return { top, bottom: top + cur.offsetHeight };
  }
  function selPin() {
    const cur = list.querySelector(".row.sel");
    if (!cur) return;
    const p = selPlace(cur), above = p.top < list.scrollTop - 1;
    const below = !above && p.bottom > list.scrollTop + list.clientHeight + 1;
    cur.classList.toggle("pintop", above);
    cur.classList.toggle("pinbot", below);
    const pinned = above || below ? "1" : "";
    if (cur.dataset.pin && (cur.dataset.pinned || "") !== pinned) {
      cur.innerHTML = pinned ? cur.dataset.pin : cur.dataset.own;
      cur.dataset.pinned = pinned;
    }
  }
  // revealSel scrolls the list just far enough to show the selection's own
  // row, as the terminal does when the selection moves or its pin is clicked.
  function revealSel() {
    const cur = list.querySelector(".row.sel");
    if (!cur) return;
    const p = selPlace(cur), pad = parseFloat(getComputedStyle(list).paddingTop) || 0;
    if (p.top < list.scrollTop) list.scrollTop = p.top - pad;
    else if (p.bottom > list.scrollTop + list.clientHeight) list.scrollTop = p.bottom - list.clientHeight + pad;
    selPin();
  }
  list.addEventListener("scroll", selPin, { passive: true });

  const sections = $("sections"), screenFoot = $("screenFoot");
  const partLines = new Map();
  const reader = crypto.randomUUID().slice(0, 16);
  let scrollNo = 0, paneQueue = Promise.resolve();
  function paneEvent(data, failed) {
    const path = "/pane?" + (data.part === "popup" ? popupSize : sizes());
    paneQueue = paneQueue.then(() => post(path, data)).catch(e => {
      failed?.();
      showErr(e);
    });
    return paneQueue;
  }
  function drawSections(screen) {
    screenFoot.hidden = !screen;
    sections.hidden = !screen || !!screen.session;
    list.setAttribute("aria-label", screen?.needs ? "needs you" : screen ? "pull requests" : "sessions");
    if (sections.hidden) {
      for (const el of sections.children) el.pendingScroll = null;
    }
    if (!screen) return;
    lines(screenFoot, screen.foot);
    const lh = parseFloat(getComputedStyle(sections).lineHeight);
    const parts = screen.parts || [];
    while (sections.childElementCount > parts.length) sections.lastChild.remove();
    parts.forEach((p, i) => {
      let el = sections.children[i];
      if (!el) el = sections.appendChild(document.createElement("div"));
      if (!p.same && p.name) partLines.set(p.name, p.lines || []);
      const rows = (p.same ? partLines.get(p.name) : p.lines || []).slice();
      // The cursor is decoration. Replacing the text under a native
      // selection as the cursor moves discards the selection.
      const cursor = p.cur >= 0 && p.cur < (p.total || rows.length);
      if (cursor) el.style.setProperty("--cursor-top", (lh * p.cur) + "px");
      if (p.box) rows.splice(p.under + 1, 0, ...p.box);
      el.style.height = (lh * p.rows) + "px";
      el.className = p.name ? (cursor ? "scrollPart hasCursor" : "scrollPart") : "";
      // scrollDiff allows even the final row at the top. Leave room
      // below it without adding selectable text or shifting line numbers.
      const tail = p.total ? p.total - (p.from || 0) - rows.length :
        p.name === "diff" ? Math.max(0, p.rows - 1) : 0;
      el.style.setProperty("--diff-tail", (lh * tail) + "px");
      const visible = rows.map(l => l || " ");
      // A block spacer preserves native scrolling without placeholder text.
      if (p.from && visible.length) visible[0] = '<span class="logSpacer" style="height:' +
        (lh * p.from) + 'px"></span>' + visible[0];
      lines(el, visible);
      // Ignore earlier snapshots only while this reader is scrolling
      // the same section. A new focus or another reader's newer scroll
      // takes precedence. Element.part is a native DOMTokenList.
      const waiting = el.pendingScroll;
      const scrollFocus = p.name === "actions" ? screen.focus.split(":pane:")[0] : screen.focus;
      if (!waiting || waiting.part !== p.name || waiting.focus !== scrollFocus ||
          (screen.by === reader ? screen.n >= waiting.n :
            screen.by !== waiting.by || screen.n !== waiting.previous)) {
        el.pendingScroll = null;
        el.scrollTop = lh * p.at;
        el.lastAt = Math.round(el.scrollTop / lh);
      }
      el.onscroll = () => {
        const at = Math.round(el.scrollTop / lh);
        if (sections.hidden || !p.name || at === el.lastAt) return;
        el.lastAt = at;
        const n = ++scrollNo;
        el.pendingScroll = {part:p.name, focus:scrollFocus, by:screen.by, previous:screen.n, n};
        paneEvent({do:"scroll", focus:screen.focus, part:p.name, at, by:reader, n}, () => {
          if (el.pendingScroll?.n === n) el.pendingScroll = null;
        });
      };
      el.onclick = e => {
        if (!getSelection().isCollapsed || e.target.closest("a")) return;
        paneEvent({do:"click", focus:screen.focus, i, part:p.name || "", ...cellAt(el, e)});
      };
    });
  }

  // A hit can change while the page keeps the same conversation HTML.
  let lastHit = 0, currentMarker = null;
  function showHit(hit, changedSel) {
    if (!changedSel && hit === lastHit && (!hit || currentMarker?.isConnected)) return;
    const marker = hit && body.querySelector('[data-hit="' + hit + '"]');
    if (hit && hit <= bodyFrom && (changedSel || hit !== lastHit) && blines < (1 << 20)) {
      asking = true;
      blines = Math.min(1 << 20, blines + bodyFrom - hit + 100);
      setTimeout(connect);
      return;
    }
    if (currentMarker) currentMarker.removeAttribute("aria-current");
    currentMarker = marker;
    if (marker) {
      marker.setAttribute("aria-current", "true");
      if (changedSel || hit !== lastHit) marker.scrollIntoView({block: "nearest"});
    }
    lastHit = hit;
  }

  // Keep native link targets and selection nodes until the click has fired
  // and any selected text has been cleared.
  let pointer = null, pendingPreview = null;
  const previewParts = [head, body, pin];
  function previewHeld() {
    if (pointer !== null) return true;
    const selection = window.getSelection?.();
    return selection && !selection.isCollapsed && previewParts.some(el => selection.containsNode(el, true));
  }
  function flushPreview() {
    if (!pendingPreview || previewHeld()) return;
    drawPreview(pendingPreview, false);
    pendingPreview = null;
    jumpBar();
  }
  for (const el of previewParts) el.addEventListener("pointerdown", e => { pointer = e; });
  function endPress(e) {
    const down = pointer;
    if (down?.pointerId !== e.pointerId) return;
    setTimeout(() => {
      if (pointer === down) { pointer = null; flushPreview(); }
    }, 0);
  }
  document.addEventListener("pointerup", endPress, true);
  document.addEventListener("pointercancel", endPress, true);
  window.addEventListener("blur", () => { pointer = null; flushPreview(); });
  document.addEventListener("selectionchange", flushPreview);

  function drawPreview(s, changedSel) {
    const atEnd = body.scrollHeight - body.scrollTop - body.clientHeight < 40;
    steps = s.steps || "";
    hitCount = s.hitCount || 0;
    const summary = (s.head || []).slice();
    if (summary.length) summary[0] = '<span data-when></span>' + summary[0];
    lines(head, summary);
    if (!s.bodySame) { // else ccs left it out: the page has it already
      const html = (s.body || []).join("\n"), from = s.bodyFrom || 0;
      if (html !== lastBody) {
        // Lines added above or dropped off the top move what's in view by
        // that many rows: keep it where it was.
        const shift = (bodyFrom - from) * (parseFloat(getComputedStyle(body).lineHeight) || 17.5), was = body.scrollTop;
        body.innerHTML = html; lastBody = html;
        if (changedSel || atEnd) body.scrollTop = body.scrollHeight;
        else body.scrollTop = was + shift;
      }
      bodyFrom = from; asking = false;
      pins = s.pins || [];
      stamps = s.stamps || [];
      markers = hitCount ? body.querySelectorAll("[data-hit]") : [];
      if (toTop && !from) { toTop = false; body.scrollTop = 0; }
    }
    if (changedSel) lastHit = 0;
    showHit(s.hit || 0, changedSel);
    pinRow();
  }

  function render(s) {
    list.hidden = divider.hidden = s.listCols === 0;
    if (!dragging && s.listCols && listCols !== s.listCols) {
      listCols = s.listCols;
      fitList();
      remeasure();
    }
    drawSections(s.screen);
    const nextFocus = s.screen?.focus || s.focus || "";
    if (focus !== nextFocus) prefix = "";
    focus = nextFocus;
    questionFocus = s.screen?.focus || s.question || "";
    runOutput = !!s.runOutput;
    promptPg = !!s.promptPg || runOutput;
    needsList = !!s.needsList;
    tabs = s.tabs || [];
    modal.classList.toggle("sessionTabs", tabs.length > 0 && !s.screen);
    lines(top, s.top);

    // The list: one element per item, including all its title and detail lines.
    const frag = document.createDocumentFragment();
    for (const r of s.rows || []) {
      const d = document.createElement("div");
      if (r.id) {
        d.className = "row" + (r.sel ? " sel" : "");
        d.dataset.id = r.id;
        d.innerHTML = r.lines.join("\n");
        if (r.aside) {
          const action = document.createElement("button");
          action.textContent = r.aside + " · ^X P";
          action.onclick = e => {
            e.stopPropagation();
            if (d.isConnected && !prefix && modal.hidden) press(["ctrl+x", "p"]);
          };
          action.ondblclick = e => e.stopPropagation();
          d.append(document.createElement("br"), action);
        }
        if (r.pin) { d.dataset.own = d.innerHTML; d.dataset.pin = r.pin[0] + "\n" + r.pin[1]; }
      } else {
        d.className = "hdr" + (r.fold ? " fold" : "");
        if (r.fold) d.dataset.fold = r.fold;
        if (r.stick) d.classList.add("sticky");
        d.innerHTML = r.header || " ";
      }
      frag.appendChild(d);
    }
    const listHTML = JSON.stringify(s.rows);
    if (list.dataset.sig !== listHTML) {
      list.replaceChildren(frag); list.dataset.sig = listHTML;
      if (s.sel !== sel) revealSel(); // moved by a key, Tab or a click: its own row comes into view
    }
    selPin();
    // The conversation: newest at the bottom, staying there unless scrolled up.
    const changedSel = s.sel !== sel;
    if (changedSel) pendingPreview = null;
    if (!changedSel && previewHeld()) {
      // A bodySame event depends on the last full body, even while deferred.
      if (!s.bodySame || !pendingPreview) pendingPreview = s;
      else Object.assign(pendingPreview, {head:s.head, hit:s.hit});
    } else {
      const preview = pendingPreview && s.bodySame ? {...pendingPreview, head:s.head, hit:s.hit} : s;
      pendingPreview = null;
      drawPreview(preview, changedSel);
    }
    const popup = !!(s.modal && s.modal.length);
    if (popup || changedSel || openingTabs?.sent || s.screen) openingTabs = null;
    waiting = !s.exclusive && !popup && !!s.question && !changedSel && document.activeElement === box && !!box.value;
    heldMouse = !!s.heldMouse && !waiting && !popup && !s.exclusive;
    bottom.classList.toggle("held", heldMouse);
    lines(bottom, waiting ? ["Question waiting · esc to answer"] : s.bottom);
    if (!s.box && !form.hidden && document.activeElement === box) boxBack = true;
    // WebKit can send another key to a hidden textarea before focus
    // moves. Keep it only while the user is finishing a draft.
    if ((popup || (!s.box && !waiting)) && document.activeElement === box) {
      boxBack = true;
      box.blur();
    }
    form.hidden = !s.box && !waiting || popup;
    if (changedSel) toTop = false;
    if (changedSel && !s.hit && blines !== bodyWant) { blines = bodyWant; setTimeout(connect); } // a new session starts from its end
    if (changedSel) { boxBack = false; switchBox(s); }
    else if ((document.activeElement !== box || (!box.value && !editedHere)) && !uploads.has(sel) && !draftT && !drafting && !draft.save && draft.held === undefined && typeof s.boxText === "string" && box.value !== s.boxText) {
      // An untouched empty box can also receive a draft from another tab: the textarea shows ccs's draft, whatever changed it.
      draft = {base: s.boxText}; box.value = s.boxText; box.classList.toggle("bash", isBash());
    }
    // /send accepts the message before terminal delivery finishes. A
    // failed delivery can arrive either side of the HTTP acknowledgement.
    // Only take it into the focused box if the user hasn't edited since.
    if (s.boxReturn > lastReturn && sentRevision === boxRevision && s.boxText && document.activeElement === box) {
      boxRevision++; // a late acknowledgement must not clear this retry
      draft = {base: s.boxText}; box.value = s.boxText;
      box.classList.toggle("bash", isBash());
    }
    draft.name = s.boxName || s.sel;
    lastReturn = s.boxReturn;
    jumpBar();
    boxKeys = !!s.boxFocus;
    sel = s.sel;
    // A popup on top.
    if (popup) {
      popupToken = s.popupToken || "";
      lines(modal, s.modal); modal.hidden = false;
    } else { modal.hidden = true; popupToken = ""; }
    // The box is back for the same session it had the keys in: give them
    // back, as ccs gives its own box the keys after a question is answered.
    if (s.box && boxBack && !popup && !openingTabs) { boxBack = false; box.focus(); }
    const actions = [...(s.keys || [])];
    if (!form.hidden && modal.hidden) {
      for (const [key, what, name] of [["^K", "cut to end", "ctrl+k"], ["^U", "cut to start", "ctrl+u"], ["^W", "cut word", "ctrl+w"], ["Alt+Y", "put back the last cut", "alt+y"]]) {
        actions.push({key, what, edit:name});
      }
    }
    renderKeys(actions);
    chord = /\^([XT])<\/span> <span[^>]*>(session|view, tools):/.exec(s.top?.[0] || "")?.[1];
  }

  function renderKeys(ks) {
    const sig = JSON.stringify(ks);
    if (keys.dataset.sig === sig) return;
    keys.dataset.sig = sig;
    const out = [];
    for (const k of ks) {
      if (!k.key) { const h = document.createElement("h3"); h.textContent = k.what; out.push(h); continue; }
      const b = document.createElement("button");
      b.type = "button";
      const kb = document.createElement("b"); kb.textContent = k.key;
      b.append(kb, " " + k.what);
      if (k.edit) b.addEventListener("click", () => editBox(k.edit));
      else if (k.press && k.press.length) b.addEventListener("click", () => {
        if (k.press.length === 1 && scrollKey(k.press[0])) return;
        if (k.press[0] === "enter" && boxKeys && !form.hidden && modal.hidden) {
          box.dispatchEvent(new KeyboardEvent("keydown", {key:"Enter", cancelable:true}));
          return;
        }
        press(k.press);
      });
      else { b.disabled = true; b.title = "Use native input or the terminal for this action"; }
      out.push(b);
    }
    keys.replaceChildren(...out);
  }

  // The columns ccs draws at: the list's first, since the conversation's
  // width follows it.
  function sizes() { const lc = fitList(); return "rows=" + (Math.floor($("pane").clientHeight / parseFloat(getComputedStyle(body).lineHeight)) + 1) + "&cols=" + cols() + "&tcols=" + tcols() + "&lcols=" + lc + "&blines=" + blines; }
  function connect() {
    if (recovering) return;
    if (es) es.close();
    sent = sizes();
    const frameSize = sent;
    es = new EventSource(base + "/events?b=" + encodeURIComponent(build) + "&" + sent);
    es.onopen = () => { conn.textContent = "live"; conn.className = ""; };
    es.onmessage = (e) => {
      const s = JSON.parse(e.data);
      if (s.reload) { reloadForBuild(s.reload, s.stopped || "ccs was updated"); return; }
      if (s.stopped) { es.close(); es = null; conn.textContent = s.stopped; conn.className = "down"; return; }
      if (s.error) { conn.textContent = s.error; conn.className = "down"; return; }
      conn.textContent = "live"; conn.className = "";
      popupSize = frameSize;
      render(s);
    };
    es.onerror = () => { conn.textContent = "reconnecting… (ccs restarting or stopped)"; conn.className = "down"; };
  }

  function scrollKey(k) {
    if ((k === "shift+down" || k === "shift+up") && modal.hidden && sections.hidden) { // the page's own scroll, not ccs's
      if (k === "shift+down") toEnd(); else toStart();
      return true;
    }
    if (needsList && modal.hidden && sections.hidden && !chord && !boxKeys) {
      const pages = {" ":1, b:-1, "ctrl+d":.5, "ctrl+u":-.5}[k];
      if (pages) {
        body.scrollBy(0, pages * body.clientHeight * .9);
        return true;
      }
    }
    if (!needsList && (k === "pgup" || k === "pgdown") && modal.hidden && sections.hidden && !chord && !promptPg) {
      body.scrollBy(0, (k === "pgup" ? -1 : 1) * body.clientHeight * .9);
      return true;
    }
    return false;
  }

  // A key as bubbletea names it.
  function keyName(e) {
    if (e.metaKey || e.isComposing) return null;
    const named = { Enter: "enter", Escape: "esc", Backspace: "backspace", Delete: "delete",
      ArrowUp: "up", ArrowDown: "down", ArrowLeft: "left", ArrowRight: "right",
      PageUp: "pgup", PageDown: "pgdown", Home: "home", End: "end" };
    if (e.key === "Tab") return e.shiftKey ? "shift+tab" : "tab";
    let k = named[e.key];
    if (k) {
      if (e.key.startsWith("Arrow") || e.key === "Home" || e.key === "End") {
        if (e.ctrlKey) k = "ctrl+" + k;
        if (e.shiftKey) k = "shift+" + k;
      }
      return e.altKey ? "alt+" + k : k;
    }
    if (e.ctrlKey) {
      let c = e.key.length === 1 ? e.key.toLowerCase() : "";
      if (e.code && e.code.startsWith("Key")) c = e.code.slice(3).toLowerCase();
      if (e.code === "BracketRight") c = "]";
      if (e.code === "Backslash") c = "\\";
      if (!c) return null;
      return (e.altKey ? "alt+" : "") + "ctrl+" + c;
    }
    if (e.altKey && e.code && e.code.startsWith("Key")) return "alt+" + e.code.slice(3).toLowerCase();
    if (e.key.length === 1 || [...e.key].length === 1) return e.altKey ? "alt+" + e.key : e.key;
    return null;
  }

  // Tab and Shift+Tab are ccs's (the next or previous session that needs
  // you), from wherever the browser's focus is: a button, a link, the keys
  // panel or the message box, as in ccs's own box. Taken here, on the
  // window before anything else sees them, so the browser's tab order never
  // moves focus instead. An IME composing text keeps them.
  window.addEventListener("keydown", (e) => {
    if (e.target.closest?.("#failedSends")) return;
    if (e.key !== "Tab" || e.isComposing || e.metaKey) return;
    if (recovering) return;
    e.preventDefault();
    e.stopImmediatePropagation();
    const k = e.shiftKey ? "shift+tab" : "tab";
    chord = false;
    if (e.target === box) press([k], syncDraft()); // ccs has the text before the selection moves
    else press([k]);
  }, true);

  document.addEventListener("keydown", (e) => {
    if (e.target === box) return;
    if (e.target.closest?.("#failedSends")) return;
    if (recovering) return;
    // The server may already have a menu where this page still shows a draft.
    if (waiting || openingTabs) { e.preventDefault(); return; }
    const k = keyName(e);
    if (!k) return;
    if (k === "ctrl+c" && (prefix || chord)) {
      press(["esc"]);
      chord = false;
    }
    if (k === "ctrl+c" && !getSelection().isCollapsed) return;
    if (k === "ctrl+c") { showErr("Ctrl+C would quit ccs: it isn't sent from here"); e.preventDefault(); return; }
    if (k === "esc" && modal.hidden) boxBack = false; // leaving for the list: the box stays left
    e.preventDefault();
    if (scrollKey(k)) return;
    // Text for ccs's box (it has the keys, as after selecting a live
    // session) goes in the page's box, the only one drawn. ? on an empty box
    // is still help, as in ccs.
    if (boxKeys && !form.hidden && modal.hidden && !chord && [...k].length === 1 && !(k === "?" && !box.value)) {
      box.focus();
      box.setRangeText(k, box.value.length, box.value.length, "end");
      box.dispatchEvent(new Event("input"));
      return;
    }
    press([k]);
  });

  let boxRevision = 0, sentRevision = -1, lastReturn = 0;
  const pendingSends = new Set();

  // A later autosave or Enter can take over the editor while a send is
  // awaiting its reply. Keep that submission separately in this tab only.
  const failedSends = new Map();
  function keepSubmission(id, name, text, err) {
    if (recovering || err.status === 409) return; // already copied for reload
    const uncertain = typeof err.draft !== "string" && (!err.status || err.status >= 500);
    const status = uncertain ? "Send unconfirmed. Check the session before retrying." : "Message not sent.";
    const label = (name || id) + " · " + status;
    const row = document.createElement("details"), heading = document.createElement("summary");
    heading.textContent = label + " Show message";
    const copy = document.createElement("textarea");
    copy.readOnly = true;
    copy.rows = 3;
    copy.value = text;
    copy.setAttribute("aria-label", label);
    copy.addEventListener("focus", () => copy.select());
    const dismiss = document.createElement("button");
    dismiss.type = "button";
    dismiss.textContent = "Discard this copy";
    dismiss.addEventListener("click", () => { failedSends.delete(row); row.remove(); });
    row.appendChild(heading);
    row.appendChild(copy);
    row.appendChild(dismiss);
    failedSends.set(row, {id, label, text});
    $("failedSends").appendChild(row);
  }
  // Keep cuts in this page, outside the system clipboard. Use textarea
  // offsets throughout so a non-BMP character stays whole.
  let cutText = "";
  function editBox(k) {
    if (recovering || openingTabs || form.hidden || !modal.hidden) return;
    let lo = box.selectionStart, hi = box.selectionEnd, text = "";
    if (k === "alt+y") {
      if (!cutText) return;
      text = cutText;
    } else {
      if (lo === hi) {
        if (k === "ctrl+k") hi = box.value.length;
        else if (k === "ctrl+u") lo = 0;
        else lo = box.value.slice(0, lo).replace(/\S+\s*$|^\s+$/u, "").length;
      }
      if (lo === hi) return;
      cutText = box.value.slice(lo, hi);
    }
    box.setRangeText(text, lo, hi, "end");
    box.dispatchEvent(new Event("input"));
    box.focus();
  }

  // The message box: Enter sends through ccs's own box (a message, !cmd or
  // /cmd as there); Esc leaves it, and ccs's chords and Tab still work.
  box.addEventListener("keydown", (e) => {
    if (form.hidden || recovering || openingTabs || !modal.hidden) { e.preventDefault(); return; }
    const k = keyName(e);
    if (chord && k) { e.preventDefault(); press([k === "ctrl+c" ? "esc" : k], syncDraft()); chord = false; return; }
    if (["ctrl+k", "ctrl+u", "ctrl+w", "alt+backspace", "alt+y"].includes(k)) {
      e.preventDefault();
      editBox(k);
      return;
    }
    if (e.key === "Enter" && !e.shiftKey && !e.isComposing) {
      e.preventDefault();
      if (waiting) { lines(bottom, ["Answer the question first · esc to show it"]); return; }
      if (uploads.has(sel)) { showErr("Image still uploading. Press Enter when it finishes."); return; }
      if (e.repeat) return;
      if (changedUnderEditor) {
        changedUnderEditor = false;
        showErr("Session changed. Check " + draft.name + " and press Enter again to continue.");
        return;
      }
      const text = box.value;
      // Flush a deletion before asking for the tab. A failed save must
      // stop this Enter, even when the user typed faster than the timer.
      if (!text.trim()) { press(["enter"], syncDraft(true)); return; }
      // Enter may repeat before the server acknowledges a message or command.
      const submission = JSON.stringify([sel, text]);
      if (pendingSends.has(submission)) return;
      pendingSends.add(submission);
      clearTimeout(draftT); draftT = 0;
      const at = sel, revision = boxRevision;
      sentRevision = revision;
      // Snapshot the draft object, not its value. Earlier writes in the
      // queue update this object. Incoming edits install a different one.
      const target = draft, edit = draft.edit, name = target.name;
      const sent = draftQueue.then(() => post("/send", { id: at, text, base: target.base })).then(() => {
        target.base = "";
        // A slow reply belongs to the submitted draft, even if the next
        // draft has exactly the same words.
        if (target === draft && edit === target.edit && box.value === text) {
          box.value = ""; box.classList.remove("bash");
          showErr("");
        }
      }, (err) => {
        if (target.edit !== edit || target.save !== sent) keepSubmission(at, name, text, err);
        // Only acknowledge the text the server explicitly kept. A stale
        // tab or focus refusal must never accept another tab's draft.
        if (typeof err.draft !== "string") {
          if (!err.status || err.status >= 500) {
            throw new Error("Send unconfirmed. Check the session before retrying. " + err.message);
          }
          throw err;
        }
        target.base = err.draft;
        showErr(target === draft ? err : target.name + " · " + err.message);
      }).finally(() => pendingSends.delete(submission));
      trackSave(target, sent);
      return;
    }
    if (e.key === "Escape" && waiting) {
      e.preventDefault();
      const seen = focus, question = questionFocus, at = sel;
      syncDraft(true).then(() => {
        if (sel !== at || focus !== seen || !waiting) return;
        boxBack = true;
        box.blur();
        post("/key?" + sizes(), {keys:["esc"], focus:question, after:"draft", reader}).then(() => showErr(""), showErr);
      }).catch(showErr);
      return;
    }
    if (e.key === "Escape") { e.preventDefault(); box.blur(); press(["esc"], syncDraft()); return; }
    const always = ["ctrl+p", "ctrl+n", "ctrl+z", "ctrl+x", "ctrl+t", "ctrl+o", "ctrl+f", "ctrl+r", "ctrl+l", "ctrl+s", "ctrl+g", "ctrl+y", "ctrl+]", "ctrl+\\", "up", "down"];
    const empty = ["alt+left", "alt+right", "?", "ctrl+b"];
    if ((runOutput && (k === "pgup" || k === "pgdown")) || always.includes(k) || (!box.value && empty.includes(k))) {
      e.preventDefault();
      if (k === "ctrl+x" || k === "ctrl+t") chord = k === "ctrl+t" ? "T" : "X";
      press([k], syncDraft()); // ccs has the text before a key that may move the selection
    }
  });
  function isBash() { return box.value.startsWith("!") && !box.value.startsWith("!!"); }
  // ccs keeps the draft: it moves with the selection there, and counts as
  // unsent text (so nothing selects another session or restarts meanwhile).
  // Only what's still waiting to go (or, forced, the box as it is), so an
  // untouched box never overwrites what was typed in ccs's own.
  let draft = {base: ""}, draftQueue = Promise.resolve();
  // A terminal key or another tab can change selection before this page
  // saves its edit. Keep only outstanding drafts, in this page, with the
  // base they really edited. A late reply still owns that same object.
  const parked = new Map();

  // A stale build cannot save to the new server. Keep a copy in this
  // page only, never in browser storage or a message to the new build.
  let recovering = false;
  function keepEditsForReload() {
    if (recovering) return true;
    const dirty = draftT || draft.save || draft.held !== undefined || draft.upload;
    if (!dirty && !parked.size && !pendingSends.size && !uploads.size && !failedSends.size) return false;
    recovering = true;
    clearTimeout(draftT); draftT = 0;
    const recovery = $("recovery"), recovered = $("recovered");
    const copies = new Map();
    function add(id, name, text) {
      const label = document.createElement("label");
      label.textContent = name || id;
      const copy = document.createElement("textarea");
      copy.readOnly = true;
      copy.rows = 4;
      copy.value = text;
      copy.placeholder = "Empty draft";
      copy.addEventListener("focus", () => copy.select());
      label.appendChild(copy);
      recovered.appendChild(label);
      copies.set(id, text);
    }
    for (const [id, entry] of parked) add(id, entry.name, entry.held);
    if (dirty) add(sel, draft.name, box.value);
    for (const item of pendingSends) {
      const [id, text] = JSON.parse(item);
      if (copies.get(id) !== text) add(id, id + " · check delivery", text);
    }
    for (const {id, label, text} of failedSends.values()) add(id, label, text);
    recovery.addEventListener("cancel", e => e.preventDefault());
    $("reloadpage").addEventListener("click", () => location.reload());
    recovery.showModal();
    return true;
  }
  let changedUnderEditor = false;
  function switchBox(s) {
    const previous = draft.name;
    if (sel && (draftT || draft.save || draft.held !== undefined)) {
      draft.held = box.value;
      parked.set(sel, draft);
    }
    clearTimeout(draftT); draftT = 0;
    changedUnderEditor = !!sel && document.activeElement === box;
    draft = parked.get(s.sel) || {base: s.boxText || ""};
    parked.delete(s.sel);
    draft.name = s.boxName || s.sel;
    boxRevision++;
    editedHere = draft.held !== undefined;
    box.value = draft.held ?? draft.base;
    box.classList.toggle("bash", isBash());
    if (editedHere && !draft.save && s.box && s.boxText === draft.base) scheduleDraft();
    if (draft.problem) showErr(draft.problem);
    else if (editedHere && !draft.save) showErr("Restored this tab’s unsaved edit for " + draft.name + ".");
    else if (parked.has(sel)) showErr("Edit for " + previous + " kept in this tab.");
    else showErr("");
  }

  // Serialise requests on a queue that always recovers. Navigation needs
  // the actual result, including a save started on blur just before click.
  function trackSave(target, saved) {
    const id = sel, edit = target.edit;
    target.save = saved;
    draftQueue = saved.then(() => {
      if (target.save !== saved) return;
      delete target.save;
      if (target.edit !== edit) return; // another edit is still waiting for its timer
      if (parked.get(id) === target) parked.delete(id);
      delete target.held;
      delete target.problem;
    }, e => {
      if (target.save !== saved) return;
      target.problem = e.message || String(e);
      showErr(target === draft ? e : target.name + " · " + target.problem);
    });
    return saved;
  }
  function syncDraft(force) {
    if (recovering) return;
    if (draft.upload) return draft.upload;
    if (!draftT && !force) return draft.save || draftQueue;
    clearTimeout(draftT); draftT = 0;
    drafting++;
    const target = draft, id = sel, text = box.value;
    const saved = draftQueue.then(async () => {
      target.base = await post("/draft", { id, text, base: target.base });
    }).finally(() => { drafting--; });
    return trackSave(target, saved);
  }
  function scheduleDraft() {
    // An autosave must include the pending marker. Preserve any typing
    // across a switch until the acknowledgement can append it.
    if (draft.upload) { draft.held = box.value; return; }
    clearTimeout(draftT);
    draftT = setTimeout(() => { draftT = 0; syncDraft(true); }, 300);
  }
  box.addEventListener("focus", () => { editedHere = false; changedUnderEditor = false; });
  box.addEventListener("blur", () => { syncDraft(); });
  box.addEventListener("input", () => {
    boxRevision++;
    editedHere = true;
    box.classList.toggle("bash", isBash());
    draft.edit = boxRevision;
    scheduleDraft();
  });
  // An image into the session's box as [Image #N], one at a time, through
  // ccs's own ^V path (pasted or dropped alike).
  let images = Promise.resolve();
  const uploads = new Map();
  function imageSuffix(text, marker) {
    return (text && !text.endsWith(" ") ? " " : "") + marker + " ";
  }
  async function uploadImage(at, target, blob, saved) {
    await saved;
    if (sel !== at || draft !== target) throw new Error("Session changed. Paste the image again.");
    // Send a fingerprint of the exact caption CCS accepted. Another tab
    // can change that same box while the file is in flight.
    const before = target.base;
    const bytes = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(before));
    const digest = Array.from(new Uint8Array(bytes), b => b.toString(16).padStart(2, "0")).join("");
    const r = await post("/image?id=" + encodeURIComponent(at), blob, blob.type, digest);
    const after = before + imageSuffix(before, r.marker);
    target.base = after;
    if (target !== draft) {
      if (parked.get(at) === target && target.held !== undefined) {
        target.held += imageSuffix(target.held, r.marker);
      }
      // Coming back to this session can show the server's marker before
      // the HTTP reply. Never add it twice or touch a replacement draft.
      if (sel !== at || draft.base !== before || draft.edit !== undefined) return;
      draft.base = after;
    }
    const marker = imageSuffix(box.value, r.marker);
    box.setRangeText(marker, box.value.length, box.value.length, "end");
    delete target.upload;
    box.dispatchEvent(new Event("input"));
  }
  function attachImage(blob) {
    const at = sel, target = draft;
    // A drop or a burst of pastes shares one result. A later success
    // mustn't erase an earlier failure. Report the original file positions.
    const batch = uploads.get(at) || {total:0, done:0, failed:[]};
    uploads.set(at, batch);
    const index = ++batch.total;
    images = images.then(async () => {
      if (sel !== at || draft !== target) throw new Error("Session changed. Paste the image again.");
      target.upload = uploadImage(at, target, blob, syncDraft(true));
      try { await target.upload; }
      finally { delete target.upload; }
    }).catch(e => {
      batch.failed.push(index);
      batch.error ||= e.message || String(e);
    }).finally(() => {
      if (++batch.done !== batch.total) return;
      uploads.delete(at);
      if (batch.failed.length) {
        const which = batch.total === 1 ? "" :
          (batch.failed.length === 1 ? "File " : "Files ") + batch.failed.join(", ") + " of " + batch.total + " failed. ";
        showErr((draft === target ? "" : target.name + " · ") + which + batch.error);
      } else if (draft === target) showErr("");
    });
  }
  box.addEventListener("paste", (e) => {
    const item = [...(e.clipboardData ? e.clipboardData.items : [])].find((i) => i.kind === "file" && i.type.startsWith("image/"));
    if (!item) return;
    e.preventDefault();
    attachImage(item.getAsFile());
  });
  // Files dragged onto the page: images drop into the box anywhere while a
  // live session's box shows. Any file drop is kept from the browser, which
  // would otherwise leave the page to open it; anything else is ignored.
  let dropT = 0;
  const hasFiles = (e) => e.dataTransfer && [...e.dataTransfer.types].includes("Files");
  const dropping = (on) => { clearTimeout(dropT); document.body.classList.toggle("dropping", on); };
  document.addEventListener("dragover", (e) => {
    if (!hasFiles(e)) return;
    e.preventDefault();
    const ok = !form.hidden;
    e.dataTransfer.dropEffect = ok ? "copy" : "none";
    dropping(ok);
    if (ok) dropT = setTimeout(() => dropping(false), 200); // dragover repeats while it's over the page
  });
  document.addEventListener("dragleave", (e) => { if (!e.relatedTarget) dropping(false); });
  document.addEventListener("drop", (e) => {
    if (!hasFiles(e)) return;
    e.preventDefault();
    dropping(false);
    if (form.hidden || recovering) return;
    const imgs = [...e.dataTransfer.files].filter((f) => f.type.startsWith("image/"));
    if (!imgs.length) return;
    imgs.forEach(attachImage);
    box.focus();
  });

  // The theme: the system's, or the one the footer's button picked (kept in
  // this browser only).
  const themeBtn = $("themebtn"), themes = ["auto", "dark", "light"];
  function setTheme(t) {
    if (t === "auto") document.documentElement.removeAttribute("data-theme");
    else document.documentElement.dataset.theme = t;
    themeBtn.textContent = "theme: " + t;
  }
  let theme = "auto";
  try { theme = localStorage.getItem("ccs-theme") || "auto"; } catch (_) {}
  if (!themes.includes(theme)) theme = "auto";
  setTheme(theme);
  themeBtn.addEventListener("click", () => {
    theme = themes[(themes.indexOf(theme) + 1) % themes.length];
    setTheme(theme);
    try { localStorage.setItem("ccs-theme", theme); } catch (_) {}
  });

  list.addEventListener("click", (e) => {
    const row = e.target.closest(".row"), fold = e.target.closest(".fold");
    if (e.target.closest("a")) return;
    boxBack = false;
    // The pinned selection: scroll the list back to it, as the terminal's
    // click on its pin does; it is selected already.
    if (row && (row.classList.contains("pintop") || row.classList.contains("pinbot"))) { revealSel(); return; }
    if (!row && !fold) return;
    const at = sel, revision = boxRevision;
    syncDraft().then(() => {
      if (sel !== at || revision !== boxRevision) return;
      return row ? post("/select", { id: row.dataset.id }) : post("/fold", { id: fold.dataset.fold });
    }).catch(showErr);
  });
  list.addEventListener("dblclick", (e) => {
    const row = e.target.closest(".row");
    if (!modal.hidden || e.target.closest("a") || e.target.closest(".fold")) return;
    if (sel && row?.dataset.id === sel) press(["enter"], syncDraft(), sel);
  });
  bottom.addEventListener("click", e => {
    body.focus();
    if (!heldMouse || chord || recovering) return;
    e.preventDefault();
    const mouse = {...cellAt(bottom, e), action:"focus"};
    post("/key?" + sizes(), {keys:[], mouse, focus, reader}).catch(showErr);
  });
  bottom.addEventListener("wheel", e => {
    if (!heldMouse || chord || recovering || !e.deltaY || e.ctrlKey || e.shiftKey) return;
    const seen = focus, cell = cellAt(bottom, e), layout = sizes();
    wheelRows(e, "held:" + seen + ":" + layout + ":" + cell.line + ":" + cell.col, rows => {
      if (!heldMouse || chord || recovering || seen !== focus || layout !== sizes()) return;
      const mouse = {...cell, action:"scroll", rows};
      return post("/key?" + layout, {keys:[], mouse, focus:seen, reader});
    });
  }, {passive:false});
  // Clicks the TUI answers, made here the same way: through the key that
  // does the same, so ccs decides as it does for its own click. The summary
  // line (the preview header's first) shows or hides the details (^X F);
  // a link on it opens as any link does.
  head.addEventListener("click", (e) => {
    if (e.target.closest("a") || !modal.hidden || getSelection().toString()) return;
    if (cellAt(head, e).line === 0) press(["ctrl+x", "f"]);
  });
  function pickTab(e) {
    if (!tabs.length || e.target.closest("a") || getSelection().toString()) return;
    const {line, col} = cellAt(e.currentTarget, e);
    const tab = tabs.find(t => line === 0 && col >= t.Start && col < t.End);
    if (tab) post("/select", {id: tab.From, tab: tab.To}).catch(showErr);
  }
  // Capture the frame at press time. A refresh between down and up must
  // never retarget a click, including one outside a newly opened popup.
  // The Keys panel sits above the modal and has its own actions and scroll.
  const inKeys = e => e.target === $("keysbtn") || keys.contains(e.target);
  let popupSize = "", popupToken = "", pressedPopup = "";
  document.addEventListener("pointerdown", e => {
    pressedPopup = "";
    if (inKeys(e)) return;
    pressedPopup = modal.hidden ? "" : popupToken;
    if (!modal.hidden && !modal.contains(e.target)) {
      e.preventDefault();
      e.stopImmediatePropagation();
    }
  }, true);
  document.addEventListener("click", e => {
    const seen = pressedPopup;
    pressedPopup = "";
    if (!seen && (modal.hidden || inKeys(e))) return;
    if (!popupToken && !seen && modal.contains(e.target)) return;
    e.preventDefault();
    e.stopImmediatePropagation();
    if (modal.hidden || !seen || seen !== popupToken || getSelection().toString()) return;
    const cell = modal.contains(e.target) ? cellAt(modal, e) : {line:-1, col:-1};
    paneEvent({do:"click", part:"popup", focus:seen, ...cell});
  }, true);
  document.addEventListener("wheel", e => {
    if (modal.hidden || !popupToken || inKeys(e) || !e.deltaY || e.ctrlKey || e.shiftKey) return;
    const seen = popupToken;
    wheelRows(e, "popup:" + seen, steps => {
      if (modal.hidden || seen !== popupToken || recovering) return;
      return paneEvent({do:"scroll", part:"popup", focus:seen, n:Math.max(-8, Math.min(8, steps))});
    }, 3); // three lines of trackpad travel per terminal wheel notch
  }, {capture:true, passive:false});

  function viewing() {
    const active = !document.hidden && document.hasFocus();
    post("/pane" + (active ? "?" + sizes() : ""), {do:"resize", part:"viewing", focus:reader}).catch(showErr);
  }
  for (const event of ["focus", "blur", "pageshow", "pagehide"]) window.addEventListener(event, viewing);
  document.addEventListener("visibilitychange", viewing);
  setInterval(() => { if (!document.hidden && document.hasFocus()) viewing(); }, 1500);
  top.addEventListener("click", (e) => {
    if (modal.hidden && tabs.length) return pickTab(e);
    if (!modal.hidden || e.target.closest("a") || getSelection().toString()) return;
    const {line, col} = cellAt(top, e);
    if (line !== 0) return;
    const title = top.textContent.split("\n")[0];
    if (!sections.hidden) return;
    let key = "esc";
    if (title.trimStart().startsWith("ccs · ")) {
      if (title.endsWith("? help") && col >= title.length - 6 && col < title.length) key = "?";
      const count = /\^Y (?:\d+ (?:waiting|asked|stuck|PRs?)(?:, )?)+/.exec(title);
      if (count && col >= count.index && col < count.index + count[0].length) key = "ctrl+y";
    }
    body.focus();
    const seen = focus;
    Promise.resolve(syncDraft()).then(() => post("/key?" + sizes(), {keys:[key], focus:seen, after:"top", reader})).catch(showErr);
  });
  $("keysbtn").addEventListener("click", () => { keys.hidden = !keys.hidden; connect(); });
  let resized = 0;
  // The sizes ccs draws at follow the page: a window resize, a zoom, a
  // scrollbar appearing or the keys panel opening all change what fits, so
  // any change in the columns measured reconnects at the new ones. Without
  // that, ccs went on wrapping at the old width and lines ran past the pane.
  let sent = "";
  function remeasure() {
    clearTimeout(resized);
    resized = setTimeout(() => { if (sizes() !== sent) connect(); }, 300);
  }
  window.addEventListener("resize", remeasure);
  if (window.ResizeObserver) { const ro = new ResizeObserver(remeasure); ro.observe(body); ro.observe(top); }
  connect();
})();
