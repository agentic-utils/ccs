// Run the page itself with controlled snapshots, timers and HTTP replies.
// No browser, server or real session is involved.
"use strict";
const assert = require("node:assert/strict");
const {test} = require("node:test");
const vm = require("node:vm");
const {createHash} = require("node:crypto");
const app = require("node:fs").readFileSync("webui/app.js", "utf8");
const settle = () => new Promise(resolve => setImmediate(resolve));

function page() {
  const timers = new Set(), requests = [], elements = {};
  const connections = [];
  let stream, reloads = 0;
  class Element {
    style = {setProperty(key, value) { this[key] = value; }};
    dataset = {};
    handlers = {};
    // HTML elements expose part as a DOMTokenList even after string assignment.
    get part() { return this.partList ||= {}; }
    set part(value) { this.part.value = value; }
    value = "";
    textContent = "";
    clientHeight = 800;
    clientWidth = 900;
    classList = {toggle() {}, contains() { return false; }, add() {}, remove() {}};
    addEventListener(k, f) { (this.handlers[k] ||= []).push(f); }
    fire(k, data) {
      for (const f of this.handlers[k] || []) f({target:this, preventDefault() {}, ...data});
    }
    dispatchEvent(e) { this.fire(e.type); }
    setRangeText(text, start, end) { this.value = this.value.slice(0, start) + text + this.value.slice(end); }
    focus() { document.activeElement = this; this.fire("focus"); }
    blur() { document.activeElement = document.body; this.fire("blur"); }
    getBoundingClientRect() { return {left:0, top:0, width:160, height:40}; }
    querySelector() { return null; }
    querySelectorAll() { return []; }
    contains(el) { return el === this || this.children.includes(el); }
    children = [];
    append(...items) { this.children.push(...items); }
    appendChild(el) { this.children.push(el); return el; }
    showModal() { this.open = true; }
    replaceChildren(...items) { this.children = items; }
    remove() {}
    removeAttribute() {}
    setAttribute() {}
  }
  const document = Object.assign(new Element(), {
    getElementById: id => elements[id] ||= new Element(),
    body: new Element(), documentElement: new Element(),
    querySelector: () => ({content:""}),
    createElement: () => new Element(), createDocumentFragment: () => new Element()
  });
  const selection = {isCollapsed:true, containsNode:el => el === elements.body};
  vm.runInNewContext(app, {
    document, window:Object.assign(new Element(), {getSelection:() => selection}), Event, TextEncoder, location:{reload(){ reloads++; }},
    crypto:{randomUUID: () => "synthetic-reader", subtle:{
      async digest(name, bytes) {
        assert.equal(name, "SHA-256");
        return createHash("sha256").update(bytes).digest();
      }
    }},
    getComputedStyle: () => ({lineHeight:"17px", paddingTop:0}),
    EventSource: class { constructor(url) { connections.push(new URLSearchParams(url.split("?")[1]).get("blines")); stream = this; } close() {} },
    setInterval: () => {},
    setTimeout: f => { timers.add(f); return f; },
    clearTimeout: f => timers.delete(f),
    fetch: (path, req) => new Promise((resolve, reject) => {
      const body = path.startsWith("/image?") ? req.body : JSON.parse(req.body);
      requests.push({path, body, headers:req.headers, resolve, reject});
    })
  }, {filename:"app.js"});
  const {box, err} = elements;
  return {
    body: elements.body, connections, document, selection,
    updated() { stream.onmessage({data:JSON.stringify({reload:"new"})}); },
    reloads: () => reloads,
    failed: () => elements.failedSends?.children || [],
    recovery: () => elements.recovery,
    copies: () => (elements.recovered?.children || []).map(row => [row.textContent, row.children[0].value]),
    box, err, requests, form:elements.boxform, focused: () => document.activeElement === box,
    pin: elements.pin, jump: elements.jump, sections: elements.sections,
    drop(...files) { document.fire("drop", {dataTransfer:{types:["Files"], files}}); },
    show(sel, boxText, boxFocus = true, extra = {}) {
      const data = {sel, boxText, box:true, boxFocus, rows:[], focus:"list:"+sel,...extra};
      stream.onmessage({data:JSON.stringify(data)});
    },
    edit(text) { box.focus(); box.value = text; box.fire("input"); },
    double(id, link = false) {
      elements.list.fire("dblclick", {target:{closest:q => q === ".row" ? {dataset:{id}} : q === "a" && link}});
    },
    key(key) { document.fire("keydown", {key}); },
    enter(repeat = false) { box.fire("keydown", {key:"Enter", repeat}); },
    tick() { const pending = [...timers]; timers.clear(); pending.forEach(f => f()); }
  };
}

function showDiff(p, focus, at, n) {
  const part = {name: "diff", at, rows: 10, cur: -1, lines: Array(80).fill("line")};
  p.show("PR", "", false, {box: false, screen: {focus, by: "synthetic-reader", n, parts: [part]}});
  return p.sections.children[0];
}

test("a scroll ignored while reviewing cannot pin the diff after Escape and g", async () => {
  const p = page();
  const el = showDiff(p, "reader", 0, 0);
  el.scrollTop = 170;
  el.onscroll();
  await settle();
  p.requests[0].resolve({ok: true, status: 204});
  await settle();
  showDiff(p, "reader", 10, 1);
  showDiff(p, "review", 10, 1);
  el.scrollTop = 510;
  el.onscroll();
  await settle();
  // A covered scroll is a no-op even when the HTTP post succeeds.
  p.requests[1]?.resolve({ok: true, status: 204});
  await settle();
  showDiff(p, "reader", 10, 1);
  showDiff(p, "reader", 0, 1);
  assert.equal(el.scrollTop, 0);
});

test("a narrow PR sends f at the width of its visible pane", async () => {
  const p = page();
  p.body.clientWidth = 184; // padding and one spare cell leave 20 cells
  p.show("PR", "", false, {box:false, screen:{focus:"pr", parts:[{name:"act", at:0, rows:5, lines:["conversation"]}]}});
  p.key("f");
  await settle();
  assert.deepEqual(Array.from(p.requests[0].body.keys), ["f"]);
  const q = new URLSearchParams(p.requests[0].path.split("?")[1]);
  assert.equal(q.get("cols"), "20");
  assert.ok(Number(q.get("tcols")) > 40);
});

test("short diffs leave space to put the last file at the top", () => {
  const p = page();
  const show = part => p.show("PR", "", false, {box:false, screen:{focus:"diff", parts:[part]}});
  show({name:"diff", cur:4, at:4, rows:10, lines:["a","b","c","d","e","f"]});
  const el = p.sections.children[0];
  assert.equal(el.scrollTop, 68);
  assert.equal(el.style["--diff-tail"], "153px");
  show({name:"diff", cur:5, at:5, rows:8, same:true});
  assert.equal(el.style["--diff-tail"], "119px");
  show({name:"act", cur:-1, at:0, rows:8, lines:["comment"]});
  assert.equal(el.style["--diff-tail"], "0px");
});

test("moving the diff cursor leaves selected code in place", () => {
  const p = page();
  const show = part => p.show("PR", "", false, {box:false, screen:{focus:"diff", parts:[part]}});
  show({name:"diff", cur:0, at:0, rows:8, lines:["first","last"]});
  const el = p.sections.children[0];
  const html = el.innerHTML;
  const writes = [];
  Object.defineProperty(el,"innerHTML",{set(v){writes.push(v);}});
  show({name:"diff", cur:1, at:0, rows:8, same:true});
  assert.deepEqual(writes, []);
  assert.equal(html, "first\nlast");
  assert.equal(el.style["--cursor-top"], "17px");
  show({name:"diff", cur:-1, at:0, rows:8, same:true});
  assert.deepEqual(writes, []);
  assert.doesNotMatch(el.className, /hasCursor/);
  show({name:"diff", cur:0, at:0, rows:8, same:true, under:0, box:["note"]});
  assert.deepEqual(writes, ["first\nnote\nlast"]);
});

test("a stale scroll cannot carry into the same part of a different PR", () => {
  const p = page();
  const el = showDiff(p, "first", 0, 0);
  el.scrollTop = 170;
  el.onscroll();
  showDiff(p, "first", 0, 0);
  assert.equal(el.scrollTop, 170, "earlier snapshots must not undo an ongoing scroll");
  showDiff(p, "second", 0, 0);
  assert.equal(el.scrollTop, 0);
});

test("failed scroll releases only its own pending position", async () => {
  const p = page();
  const el = showDiff(p, "same", 0, 0);
  el.scrollTop = 170;
  el.onscroll();
  el.scrollTop = 340;
  el.onscroll();
  await settle();
  p.requests[0].reject(new Error("offline"));
  await settle();
  showDiff(p, "same", 0, 0);
  assert.equal(el.scrollTop, 340);
  p.requests[1].reject(new Error("offline"));
  await settle();
  showDiff(p, "same", 0, 0);
  assert.equal(el.scrollTop, 0);
});

test("keep the first scroll pending until this reader gets its own acknowledgement", () => {
  const p = page();
  const part = {name: "diff", at: 0, rows: 12, cur: -1, lines: Array(120).fill("line")};
  const show = (by, n) => p.show("PR", "", false, {box: false, screen: {focus: "same", by, n, parts: [part]}});
  show();
  const el = p.sections.children[0];
  el.scrollTop = 170;
  el.onscroll();
  show();
  assert.equal(el.scrollTop, 170);
  show("other", 5);
  assert.equal(el.scrollTop, 0);
  el.scrollTop = 340;
  el.onscroll();
  show("other", 5);
  assert.equal(el.scrollTop, 340);
  show("synthetic-reader", 2);
  assert.equal(el.scrollTop, 0);
});

test("a hidden PR section cannot pin the next visit or send stale scrolls", async () => {
  const p = page();
  const el = showDiff(p, "reader", 0, 0);
  el.scrollTop = 170;
  el.onscroll();
  await settle();
  p.show("chat", "");
  el.scrollTop = 340;
  el.onscroll();
  p.requests[0].resolve(new Response(null, {status: 204}));
  await settle();
  showDiff(p, "reader", 0, 0);
  assert.equal(el.scrollTop, 0);
  assert.equal(p.requests.length, 1);
});

test("PR tabs stay clear of chat overlays, even if the hidden conversation scrolls", () => {
  const p = page();
  p.body.scrollHeight = 2400;
  p.show("A", "", false, {body:["message"], pins:[{at:1, row:"last question"}]});
  p.body.scrollTop = 680;
  p.body.fire("scroll");
  assert.equal(p.pin.hidden, false);
  assert.equal(p.jump.hidden, false);
  for (const needs of [false, true]) {
    p.show("PR", "", false, {screen:{needs, parts:[]}, bodySame:true, box:false});
    assert.equal(p.pin.hidden, true);
    assert.equal(p.jump.hidden, true);
    p.body.fire("scroll");
    assert.equal(p.pin.hidden, true);
    assert.equal(p.jump.hidden, true);
    p.show("A", "", false, {screen:{needs:true, session:true}, bodySame:true});
    assert.equal(p.pin.hidden, false);
    assert.equal(p.jump.hidden, false);
  }
  p.show("A", "", false, {bodySame:true});
  assert.equal(p.body.scrollTop, 680);
  assert.equal(p.pin.innerHTML, "last question");
  assert.equal(p.pin.hidden, false);
});

test("a new selection cannot take Enter from an editor", async () => {
  const p = page();
  p.show("A", "original");
  p.edit("unfinished");
  p.show("B", "!run b");
  p.enter();
  p.enter(true);
  await settle();
  assert.equal(p.requests.length, 0);
  assert.match(p.err.textContent, /session changed/i);
  p.enter();
  await settle();
  assert.deepEqual(p.requests[0].body, {id:"B", text:"!run b", base:"!run b"});
  p.show("A", "changed elsewhere");
  assert.equal(p.box.value, "unfinished");
  p.requests[0].resolve(new Response(null, {status:204}));
  p.edit("revised");
  p.tick();
  await settle();
  assert.deepEqual(p.requests[1].body, {id:"A", text:"revised", base:"original"});
});


for (const fail of [true, false]) {
  test("later keys wait for the first batch, refused = " + fail, async () => {
    const p = page();
    p.show("A", "", false);
    p.key("x");
    for (const k of ["e", "Backspace", "u", "v", "w", "1", "2", "3", "4", "5", "6", "7", "8"]) p.key(k);
    await settle();
    assert.equal(p.requests.length, 1);
    assert.deepEqual(p.requests[0].body.keys, ["x"]);
    p.requests[0].resolve(new Response(null, {status:204}));
    await settle();
    assert.deepEqual(p.requests[1].body.keys, ["e","backspace","u","v","w","1","2","3"]);
    const reply = fail ? new Response("stale edit", {status:422}) : new Response(null, {status:204});
    p.requests[1].resolve(reply);
    await settle();
    if (fail) {
      assert.equal(p.requests.length, 2);
      assert.match(p.err.textContent, /stale edit/);
      assert.match(p.err.textContent, /later keys/i);
      p.key("z");
      await settle();
      assert.deepEqual(p.requests[2].body.keys, ["z"]);
    } else {
      assert.deepEqual(p.requests[2].body.keys, ["4","5","6","7","8"]);
    }
    p.requests[2].resolve(new Response(null, {status:204}));
    await settle();
    assert.equal(p.err.textContent, "");
  });
}

test("an unsaved deletion survives a switch and another snapshot", () => {
  const p = page();
  p.show("A", "original");
  p.edit("");
  p.show("B", "other");
  p.show("A", "original");
  p.box.blur();
  p.show("A", "original");
  assert.equal(p.box.value, "");
});

for (const kind of ["draft", "send"]) {
  test("a late " + kind + " refusal keeps the original edit", async () => {
    const p = page();
    p.show("A", "original");
    p.edit("unfinished");
    if (kind === "draft") p.tick();
    else p.enter();
    await settle();
    p.show("B", "other");
    assert.equal(p.requests[0].path, "/" + kind);
    p.requests[0].resolve(new Response("refused", {status:422}));
    await settle();
    assert.match(p.err.textContent, /A.*refused/);
    assert.equal(p.box.value, "other");
    p.show("A", "original");
    assert.equal(p.box.value, "unfinished");
    assert.match(p.err.textContent, /refused/);
    assert.equal(p.requests.length, 1);
  });
}

for (const editAgain of [false, true]) {
  test("send reply after a round trip, edited again = " + editAgain, async () => {
    const p = page();
    p.show("A", "");
    p.edit("one");
    p.enter();
    await settle();
    p.show("B", "other");
    p.show("A", "");
    assert.equal(p.box.value, "one");
    if (editAgain) p.edit("one");
    p.requests[0].resolve(new Response(null, {status:204}));
    await settle();
    assert.equal(p.box.value, editAgain ? "one" : "");
  });
}

test("another keystroke in the same focused box cannot dismiss the switch", async () => {
  const p = page();
  p.show("A", "");
  p.edit("one");
  p.show("B", "!command");
  p.box.value += "x";
  p.box.fire("input");
  p.enter();
  await settle();
  assert.equal(p.requests.length, 0);
  assert.match(p.err.textContent, /session changed/i);
});

for (const kind of ["timeout", "offline", "rejected", "retained", "ok"]) {
  test("a later draft cannot hide an earlier send: " + kind, async () => {
    const p = page();
    p.show("A", "base", true, {boxName:"worker"});
    p.edit("first");
    p.enter();
    await settle();
    p.edit("later");
    p.tick();
    await settle();
    assert.equal(p.requests.length, 1);
    const first=p.requests[0];
    if(kind === "offline") first.reject(new TypeError("lost"));
    else if(kind === "timeout") first.resolve(new Response("timeout", {status:503}));
    else if(kind === "rejected") first.resolve(new Response("no longer selected", {status:422}));
    else if(kind === "retained") first.resolve(new Response(JSON.stringify({error:"refused", draft:"first"}), {status:422, headers:{"Content-Type":"application/json"}}));
    else first.resolve(new Response(null,{status:204}));
    await settle();
    assert.equal(p.requests.length,2);
    const later=p.requests[1];
    assert.match(later.path,/^\/draft/);
    assert.equal(later.body.text,"later");
    assert.equal(later.body.base,kind==="ok" ? "" : kind==="retained" ? "first" : "base");
    later.resolve(Response.json("later"));
    await settle();
    assert.equal(p.box.value, "later");
    p.show("B","elsewhere");
    p.show("A","later");
    assert.equal(p.requests.length,2);
    if (kind==="ok") {
      assert.equal(p.failed().length, 0);
      p.updated();
      assert.equal(p.reloads(),1);
      return;
    }
    assert.equal(p.failed().length,1);
    const [heading, copy] = p.failed()[0].children;
    assert.match(heading.textContent,/worker/);
    assert.match(heading.textContent, kind==="offline"||kind==="timeout" ? /check.*before retrying/i : /not sent/i);
    assert.equal(copy.value,"first");
    assert.equal(copy.readOnly,true);
    p.updated();
    assert.equal(p.reloads(),0);
    assert.equal(p.copies()[0][1],"first");
    assert.equal(p.requests.length,2);
  });
}

test("an edit before the autosave timer fires keeps a refused message", async () => {
  const p = page();
  p.show("A", "");
  p.edit("first"); p.enter();
  await settle();
  p.edit("later");
  p.requests[0].resolve(new Response("refused", {status:422}));
  await settle();
  assert.equal(p.failed()[0].children[1].value, "first");
  p.tick();
  await settle();
  assert.equal(p.requests[1].body.text, "later");
  p.requests[1].resolve(Response.json("later"));
  await settle();
  assert.equal(p.failed().length, 1);
  assert.equal(p.box.value, "later");
});

test("a draft save alone is never reported as a failed send", async () => {
  const p = page();
  p.show("A", "");
  p.edit("draft"); p.tick();
  await settle();
  p.requests[0].resolve(new Response("refused", {status:422}));
  await settle();
  assert.equal(p.failed().length, 0);
  assert.equal(p.box.value, "draft");
});

test("another Enter cannot erase a refused submission or replay it on dismiss", async () => {
  const p = page();
  p.show("A", "");
  p.edit("first"); p.enter();
  await settle();
  p.edit("second"); p.enter();
  p.requests[0].resolve(new Response("refused", {status:422}));
  await settle();
  p.requests[1].resolve(new Response(null, {status:204}));
  await settle();
  assert.equal(p.box.value,"");
  assert.equal(p.failed()[0].children[1].value, "first");
  p.failed()[0].children[2].fire("click");
  p.updated();
  assert.equal(p.reloads(),1);
  assert.equal(p.requests.length,2);
});

for (const timeout of [false, true]) {
  test("lost send reply, timed out = " + timeout, async () => {
    const p = page();
    p.show("A", "");
    p.edit("check first");
    p.enter();
    await settle();
    p.show("B", "other");
    if (timeout) p.requests[0].resolve(new Response("timeout", {status:503}));
    else p.requests[0].reject(new TypeError("connection lost"));
    await settle();
    assert.match(p.err.textContent, /A.*check.*before retrying/i);
    p.show("A", "");
    p.tick();
    await settle();
    assert.equal(p.requests.length, 1);
    assert.equal(p.box.value, "check first");
  });
}

function paste(p) {
  const item = {kind:"file", type:"image/png", getAsFile:() => new Blob(["fixture"], {type:"image/png"})};
  p.box.fire("paste", {clipboardData:{items:[item]}});
}

async function startUpload(p) {
  p.show("A", "caption");
  p.box.focus();
  paste(p);
  await settle();
  assert.equal(p.requests[0].path, "/draft");
  p.requests[0].resolve(Response.json("caption"));
  await settle();
  const upload = p.requests[1];
  assert.equal(upload.path, "/image?id=A");
  return upload;
}

for (const mode of ["late", "no snapshot", "typing", "away", "new draft"]) {
  test("image acknowledgement belongs to the original edit, " + mode, async () => {
    const p = page();
    const upload = await startUpload(p);
    const marked = "caption [Image #1] ";
    if (mode === "typing" || mode === "away") {
      p.edit("caption revised");
      p.tick();
      await settle();
      assert.equal(p.requests.length, 2);
    }
    p.show("B", "other");
    if (mode !== "away") p.show("A", mode === "no snapshot" ? "caption" : mode === "new draft" ? "new" : marked);
    upload.resolve(Response.json({marker:"[Image #1]"}));
    await settle();
    if (mode === "away") {
      assert.equal(p.box.value, "other");
      p.show("A", marked);
    }
    const want = mode === "typing" || mode === "away" ? "caption revised [Image #1] " :
      mode === "new draft" ? "new" : marked;
    assert.equal(p.box.value, want);
    p.box.focus();
    p.enter();
    await settle();
    assert.deepEqual(p.requests[2].body, {id:"A", text:want, base:mode === "new draft" ? "new" : marked});
    assert.equal(upload.headers["X-CCS-Draft"], createHash("sha256").update("caption").digest("hex"));
  });
}

test("a refused caption never uploads a file", async () => {
  const p = page();
  p.show("A", "old");
  p.edit("new caption");
  paste(p);
  await settle();
  p.requests[0].resolve(new Response("newer draft elsewhere", {status:422}));
  await settle();
  assert.equal(p.requests.length, 1);
  assert.equal(p.box.value, "new caption");
  assert.match(p.err.textContent, /newer draft/);
});

test("every failed position in the drop is reported", async () => {
  const p = page();
  p.show("A", "");
  const file = new Blob(["one"], {type:"image/png"});
  p.drop(file, file);
  await settle();
  for (let i = 0; i < 2; i++) {
    p.requests[2*i].resolve(Response.json(""));
    await settle();
    p.requests[2*i+1].resolve(new Response("bad file " + i, {status:422}));
    await settle();
  }
  assert.equal(p.box.value, "");
  assert.match(p.err.textContent,/Files 1, 2 of 2 failed.*bad file 0/);
});

test("a successful second file keeps a failed drop visible", async () => {
  const p = page();
  p.show("A", "caption");
  const file = body => new Blob([body], {type:"image/png"});
  p.drop(file("one"),file("two"));
  await settle();
  p.requests[0].resolve(Response.json("caption"));
  await settle();
  p.requests[1].resolve(new Response("not a PNG", {status:422}));
  await settle();
  p.requests[2].resolve(Response.json("caption"));
  await settle();
  assert.equal(await p.requests[3].body.text(),"two");
  p.requests[3].resolve(Response.json({marker:"[Image #1]"}));
  await settle();
  assert.equal(p.box.value, "caption [Image #1] ");
  assert.match(p.err.textContent,/1 of 2.*not a PNG/i);
  assert.equal(p.requests.length,4);
  // A fresh paste can recover after the partial failure.
  paste(p);
  await settle();
  p.requests[4].resolve(Response.json(p.box.value));
  await settle();
  p.requests[5].resolve(Response.json({marker:"[Image #2]"}));
  await settle();
  assert.equal(p.err.textContent,"");
  assert.equal(p.box.value,"caption [Image #1] [Image #2] ");
});

test("two images follow one another, with the normalised base", async () => {
  const p = page();
  p.show("A", "");
  p.edit("🌱\nnotes");
  paste(p);
  paste(p);
  await settle();
  const caption = "🌱 notes";
  p.requests[0].resolve(Response.json(caption));
  await settle();
  const first = p.requests[1];
  assert.equal(first.headers["X-CCS-Draft"], createHash("sha256").update(caption).digest("hex"));
  first.resolve(Response.json({marker:"[Image #1]"}));
  await settle();
  const marked = caption + " [Image #1] ";
  assert.deepEqual(p.requests[2].body, {id:"A", text:"🌱\nnotes [Image #1] ", base:marked});
  p.requests[2].resolve(Response.json(marked));
  await settle();
  p.enter();
  assert.match(p.err.textContent, /still uploading/);
  assert.equal(p.requests.length, 4);
  p.requests[3].resolve(Response.json({marker:"[Image #2]"}));
  await settle();
  p.enter();
  await settle();
  assert.deepEqual(p.requests[4].body, {id:"A", text:"🌱\nnotes [Image #1] [Image #2] ", base:marked + "[Image #2] "});
});

test("changing session during the caption save stops the upload", async () => {
  const p = page();
  p.show("A", "first");
  paste(p);
  await settle();
  p.show("B", "other");
  p.requests[0].resolve(Response.json("first"));
  await settle();
  assert.equal(p.requests.length, 1);
  assert.equal(p.box.value, "other");
  assert.match(p.err.textContent, /session changed/i);
});

test("a double-click opens just the selected row, never a link or a plain Enter", async () => {
  const p = page();
  p.show("A", "", false);
  p.double("B");
  p.double("A", true);
  await settle();
  assert.equal(p.requests.length, 0);
  p.double("A");
  await settle();
  assert.deepEqual(p.requests[0].body.keys, ["enter"]);
  assert.equal(p.requests[0].body.activate, "A");
  assert.equal(p.requests[0].body.focus, "list:A");
  p.requests[0].resolve(new Response(null, {status:204}));
  p.key("Enter");
  await settle();
  assert.equal(p.requests[1].body.activate, undefined);
});

test("a session form explicitly releases a focused draft until chat returns", async () => {
  const p = page();
  p.show("A", "parked");
  p.box.focus();
  p.show("A", "parked", false, {box:false, focus:"name"});
  assert.equal(p.focused(), false);
  assert.equal(p.form.hidden, true);
  p.key("a");
  await settle();
  assert.deepEqual(p.requests[0].body.keys, ["a"]);
  assert.equal(p.requests[0].body.focus, "name");
  p.show("A", "parked");
  assert.equal(p.focused(), true);
  assert.equal(p.box.value, "parked");
});

test("a task filter owns typing and Escape while preserving the hidden chat draft", async () => {
 const p=page();
 p.show("A","draft");
 p.box.focus();
 p.show("A","draft",true,{modal:["Blocked"],focus:"list:blocked"});
 assert.equal(p.focused(), false);
 assert.equal(p.form.hidden, true);
 p.key("r");
 p.key("Enter");
 await settle();
 assert.deepEqual(p.requests[0].body.keys,["r"]);
 p.requests[0].resolve(new Response(null,{status:204}));
 await settle();
 assert.deepEqual(p.requests[1].body.keys,["enter"]);
 p.requests[1].resolve(new Response(null,{status:204}));
 await settle();
 p.key("Escape");
 await settle();
 assert.deepEqual(p.requests[2].body.keys,["esc"]);
 p.requests[2].resolve(new Response(null,{status:204}));
 p.show("A","draft");
 assert.equal(p.box.value,"draft");
 assert.equal(p.focused(),true);
 assert.equal(p.form.hidden,false);
 assert.ok(p.requests.every(r=>r.path.startsWith("/key?")));
});

test("a failed hidden draft does not trap the user inside lists", async () => {
 const p=page();
 p.show("A","base");
 p.edit("new draft");
 p.tick();
 await settle();
 p.requests[0].resolve(new Response("conflict",{status:422}));
 await settle();
 p.show("A","other",true,{modal:["Todo"],focus:"list:filter"});
 p.key("Escape");
 await settle();
 assert.deepEqual(p.requests[1]?.body.keys,["esc"]);
 p.requests[1].resolve(new Response(null,{status:204}));
 p.show("A","other");
 assert.equal(p.box.value,"new draft");
 assert.equal(p.focused(),true);
});

for (const key of ["o", "g", "y"]) {
  test("Enter cannot submit a draft while Ctrl+" + key.toUpperCase() + " opens a board", async () => {
    const p = page();
    p.show("A", "");
    p.edit("!unfinished");
    p.box.fire("keydown", {key, ctrlKey:true});
    p.enter();
    p.key("Enter");
    await settle();
    assert.deepEqual(p.requests.map(r => r.path), ["/draft"]);
    p.requests[0].resolve(new Response(null, {status:204}));
    await settle();
    assert.deepEqual(p.requests.map(r => r.path.split("?")[0]), ["/draft", "/key"]);
    assert.deepEqual(p.requests[1].body.keys, ["ctrl+" + key]);
    p.requests[1].resolve(new Response(null, {status:204}));
    await settle();
    p.show("A", "!unfinished", false, {box:false, screen:{focus:"board", parts:[]}});
    p.show("A", "!unfinished");
    assert.equal(p.box.value, "!unfinished");
    assert.equal(p.focused(), true);
  });
}

test("Enter after Ctrl+T Y waits for Needs you", async () => {
  const p = page();
  p.show("A", "draft");
  p.box.focus();
  p.box.fire("keydown", {key:"t", ctrlKey:true});
  p.box.fire("keydown", {key:"y"});
  p.enter();
  await settle();
  assert.deepEqual(p.requests[0].body.keys, ["ctrl+t"]);
  p.requests[0].resolve(new Response(null, {status:204}));
  await settle();
  assert.equal(p.requests.length, 2);
  assert.deepEqual(p.requests[1].body.keys, ["y"]);
  assert.equal(p.box.value, "draft");
});

test("Ctrl+X Y keeps chat focus when copying a reply", () => {
  const p = page();
  p.show("A", "draft");
  p.box.focus();
  p.box.fire("keydown", {key:"x", ctrlKey:true});
  p.box.fire("keydown", {key:"y"});
  assert.equal(p.focused(), true);
});

test("Enter while opening the task list cannot submit chat",async()=>{
 const p=page();
 p.show("A","draft");
 p.box.focus();
 p.box.fire("keydown",{key:"o",ctrlKey:true});
 p.enter();
 await settle();
 assert.equal(p.requests.length,1);
 assert.deepEqual(p.requests[0].body.keys,["ctrl+o"]);
 p.requests[0].resolve(new Response("stale",{status:422}));
 await settle();
 assert.equal(p.box.value,"draft");
 assert.equal(p.focused(),true);
 p.enter();
 await settle();
 assert.equal(p.requests[1].path,"/send");
});

test("a popup changing session never restores focus to another box",()=>{
 const p=page();
 p.show("A","draft");
 p.box.focus();
 p.show("A","draft",true,{modal:["Todo"]});
 p.show("B","other");
 assert.equal(p.focused(),false);
 assert.equal(p.box.value,"other");
});

test("an update offers a copy of parked and current edits before reloading", async () => {
  const p = page();
  p.show("A", "old");
  p.edit("before <a> & after");
  p.show("B", "");
  p.edit("B text");
  p.updated();
  assert.equal(p.reloads(), 0);
  assert.equal(p.recovery().open, true);
  assert.deepEqual(p.copies(), [["A", "before <a> & after"], ["B", "B text"]]);
  p.tick();
  p.key("Enter");
  await settle();
  assert.equal(p.requests.length, 0);
});

test("a rejected save from an old build cannot erase a draft", async () => {
  const p = page();
  p.show("A", "old");
  p.edit("next");
  p.tick();
  await settle();
  p.requests[0].resolve(new Response("old build", {status:409}));
  await settle();
  assert.equal(p.reloads(), 0);
  assert.deepEqual(p.copies(), [["A","next"]]);
  p.updated();
  assert.equal(p.copies().length, 1);
});

test("a send in flight and a later edit are both recoverable without replay", async () => {
  const p = page();
  p.show("A", "queued");
  p.enter();
  await settle();
  p.edit("later");
  p.updated();
  p.tick();
  await settle();
  assert.equal(p.reloads(), 0);
  assert.deepEqual(p.copies(), [["A", "later"], ["A · check delivery", "queued"]]);
  assert.equal(p.requests.length, 1);
  p.requests[0].resolve(new Response(null,{status:204}));
  await settle();
  assert.equal(p.copies().length,2);
});

test("an update with a saved draft still reloads automatically", async () => {
  const p = page();
  p.show("A", "");
  p.edit("saved");
  p.tick();
  await settle();
  p.requests[0].resolve(Response.json("saved"));
  await settle();
  p.updated();
  assert.equal(p.reloads(),1);
});

test("an earlier search hit stays in the expanded preview without reconnecting", () => {
  const p = page(), body = p.body;
  body.scrollHeight = 34000;
  let reveals = 0;
  const marker = {
    isConnected:true, setAttribute() {}, removeAttribute() {},
    scrollIntoView() { reveals++; body.scrollTop = 1700; }
  };
  body.querySelector = selector => selector === '[data-hit="500"]' && body.innerHTML.includes("needle") ? marker : null;
  p.show("A", "", false, {body:["tail"], bodyFrom:3000, hit:500});
  p.tick();
  assert.deepEqual(p.connections, ["2000", "4600"]);
  p.show("A", "", false, {body:["needle", "tail"], bodyFrom:400, hit:500});
  body.fire("scroll");
  p.show("A", "", false, {bodySame:true, hit:500});
  p.tick();
  assert.equal(reveals, 1);
  assert.deepEqual(p.connections, ["2000", "4600"]);
  body.scrollTop = body.scrollHeight - body.clientHeight;
  body.fire("scroll");
  assert.deepEqual(p.connections, ["2000", "4600", "2000"]);
});

test("preview keeps the pressed link through streaming and applies the latest body on release", () => {
  const p = page();
  p.show("A", "", false, {body:["original"]});
  p.body.fire("pointerdown", {pointerId:1});
  p.show("A", "", false, {body:["replacement"]});
  p.show("A", "", false, {bodySame:true});
  assert.equal(p.body.innerHTML, "original");
  p.document.fire("pointerup", {pointerId:1});
  p.tick();
  assert.equal(p.body.innerHTML, "replacement");
});

test("streaming waits until the reader clears a dragged selection", () => {
  const p = page();
  p.show("A", "", false, {body:["original"]});
  p.body.fire("pointerdown", {pointerId:1});
  p.selection.isCollapsed = false;
  p.show("A", "", false, {body:["first"]});
  p.document.fire("pointerup", {pointerId:1});
  p.tick();
  p.show("A", "", false, {body:["latest"]});
  assert.equal(p.body.innerHTML, "original");
  p.selection.isCollapsed = true;
  p.document.fire("selectionchange");
  assert.equal(p.body.innerHTML, "latest");
});

test("cut and restore edit the draft without sending keys to the session", async () => {
  for (const [key, at, left, cut] of [["k", 3, "🌙 ", "word"], ["u", 3, "word", "🌙 "], ["w", 7, "🌙 ", "word"]]) {
    const p = page();
    p.show("one", "🌙 word");
    p.box.selectionStart = p.box.selectionEnd = at;
    p.box.fire("keydown", {key, ctrlKey:true});
    assert.equal(p.box.value, left);
    p.box.selectionStart = p.box.selectionEnd = 0;
    p.box.fire("keydown", {key:"¥", code:"KeyY", altKey:true});
    assert.equal(p.box.value, cut + left);
    p.tick();
    await settle();
    assert.ok(p.requests.every(r => r.path.startsWith("/draft")));
  }
});

test("held wheel batches by distance, waits for replies and drops stale movement", async () => {
  const p = page(), bottom = p.document.getElementById("bottom");
  const show = focus => p.show("one", "", false, {box:false, heldMouse:true, focus});
  const wheel = (deltaY, deltaMode = 0) => bottom.fire("wheel", {deltaY, deltaMode, clientX:10, clientY:10});
  show("first");
  for (let i = 0; i < 170; i++) wheel(0.5);
  assert.equal(p.requests.length, 0);
  p.tick();
  await settle();
  assert.equal(p.requests.length, 1);
  assert.equal(p.requests[0].body.mouse.rows, 5);
  for (let i = 0; i < 60; i++) { wheel(-1); p.tick(); }
  assert.equal(p.requests.length, 1);
  p.requests[0].resolve({ok:true, status:204});
  await settle();
  p.tick();
  await settle();
  assert.equal(p.requests[1].body.mouse.rows, -3);
  wheel(-8);
  p.requests[1].resolve({ok:true, status:204});
  await settle();
  show("second");
  p.tick();
  await settle();
  assert.equal(p.requests.length, 2);
  wheel(2, 1);
  p.tick();
  await settle();
  assert.equal(p.requests[2].body.mouse.rows, 2);
  assert.equal(p.requests[2].body.focus, "second");
});

test("shell warning follows Go whitespace immediately", () => {
  const p = page();
  p.show("A", "");
  let bash;
  p.box.classList.toggle = (name, on) => { if (name === "bash") bash = on; };
  for (const space of ["  ", "\n\t", "\u0085", "\u2003"]) {
    p.edit(space + "!echo");
    assert.equal(bash, true);
    p.edit(space + "!!echo");
    assert.equal(bash, false);
  }
});

test("popup wheel batches distance, waits for replies and drops stale motion", async () => {
  const p = page();
  const show = popupToken => p.show("A", "", false, {modal:["help"], popupToken});
  show("one");
  const wheel = (deltaY, deltaMode = 0) => p.document.fire("wheel", {deltaY, deltaMode});
  const keys = p.document.getElementById("keys");
  const untouched = {target:keys, preventDefault() { assert.fail("popup stole Keys input"); }};
  p.document.fire("pointerdown", untouched);
  p.document.fire("click", untouched);
  p.document.fire("wheel", {...untouched, deltaY:120});
  wheel(10);
  p.tick();
  await settle();
  assert.equal(p.requests.length, 0);
  for (let i = 0; i < 100; i++) wheel(1);
  p.tick();
  await settle();
  assert.equal(p.requests.length, 1);
  assert.equal(p.requests[0].body.n, 2);
  wheel(-6, 1);
  p.tick();
  await settle();
  assert.equal(p.requests.length, 1);
  p.requests[0].resolve({ok:true,status:204});
  await settle();
  p.tick();
  await settle();
  assert.equal(p.requests[1].body.n, -1);
  wheel(200);
  p.show("A", "", false, {box:false, heldMouse:true, focus:"question"});
  p.document.getElementById("bottom").fire("wheel", {deltaY:2, deltaMode:1, clientX:10, clientY:10});
  p.requests[1].resolve({ok:true,status:204});
  await settle();
  p.tick();
  await settle();
  assert.equal(p.requests.length, 3);
  assert.equal(p.requests[2].body.mouse.rows, 2);
  p.requests[2].resolve({ok:true,status:204});
  await settle();
  show("two");
  wheel(200);
  show("three");
  p.tick();
  await settle();
  assert.equal(p.requests.length, 3);
});
