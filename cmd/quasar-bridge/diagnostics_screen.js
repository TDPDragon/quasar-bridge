"use strict";
// «Экран»: the 25×16 LED screen of the Station Max. With «Часы Яндекса» the
// page only shows what the Yandex cloud and the speaker draw. With «Мои
// экраны» it is an editor: a library of the user's screens, each a picture or
// an animation with screen-painter's clock on top, drawn right on the matrix.

const SW = 25, SH = 16, SPX = SW * SH;
const screenFaceNames = { classic: "Классика", bold: "Жирные", tall: "Узкие", dots: "Точки", binary: "Двоичные", bar: "Полоски" };
const screenGroupNames = { oknix: "Алиса слушает и думает", scenario_emotion: "Эмоции и подтверждения", emotion: "Радость и удивление", media: "Плеер", calls: "Звонки", rcu_volume: "Громкость с пульта", timer: "Таймер", alarm: "Будильник", bluetooth: "Bluetooth", mics: "Микрофоны", boot: "Первое включение", orchestra: "Оркестр", "": "Разное" };
const screenLevels = [[255, "Полная яркость"], [170, "Ярко"], [110, "Средне"], [70, "Тускло"], [30, "Еле видно"]];
const screenFileFormat = "quasar-bridge-screen";
const screenView = {
  data: null, cfg: null, list: [], items: new Map(), changed: new Set(), deleted: new Set(), busy: false,
  view: "edit", stage: null, frame: 0, tool: "brush", level: 255, playing: false, playStart: 0, undo: [], redo: [],
  clock: null, clockKey: "", clockError: "", clockTimer: 0, statics: new Map(), anims: new Map(), tiles: new Set(),
  raf: 0, observer: null, stroke: null, hover: null, builtinShown: false, clockPop: false
};

// ---------- data ----------

function screenB64(px) {
  let text = "";
  for (let i = 0; i < px.length; i += 0x2000) text += String.fromCharCode.apply(null, px.subarray(i, i + 0x2000));
  return btoa(text);
}
function screenUnB64(text) {
  const raw = atob(text || ""), px = new Uint8Array(raw.length);
  for (let i = 0; i < raw.length; i++) px[i] = raw.charCodeAt(i);
  return px;
}
function screenDecode(anim) {
  const frames = (anim.frames || []).map(frame => ({ ms: Math.max(10, frame.ms || 20), px: screenUnB64(frame.px) }));
  return { w: anim.w || SW, h: anim.h || SH, frames, total: frames.reduce((sum, frame) => sum + frame.ms, 0) || 1, trimmed: anim.trimmed || 0 };
}
function screenFrameAt(anim, now) {
  if (!anim || !anim.frames.length) return null;
  let t = now % anim.total;
  for (const frame of anim.frames) { if (t < frame.ms) return frame; t -= frame.ms; }
  return anim.frames[anim.frames.length - 1];
}
function screenLimit(name) { return screenView.data?.limits?.[name] || (name === "frames" ? 400 : 60); }
function screenClamp(value, low, high) { return Math.max(low, Math.min(high, Math.round(Number(value) || 0))); }

// A clock as the panel keeps it: every field present, unknown values replaced.
function screenClockFull(raw = {}) {
  const pick = (value, allowed, fallback) => allowed.includes(value) ? value : fallback;
  return {
    face: pick(raw.face, Object.keys(screenFaceNames), "classic"), hour24: raw.hour24 !== false,
    colon: pick(raw.colon, ["blink", "steady", "off"], "blink"), seconds: pick(raw.seconds, ["none", "bar", "dot"], "none"),
    align: pick(raw.align, ["center", "left"], "center"), size: pick(raw.size, ["s", "m", "l"], ""), hide: raw.hide === true,
    dx: screenClamp(raw.dx, -24, 24), dy: screenClamp(raw.dy, -15, 15)
  };
}
const screenSizeNames = [["s", "Маленькие"], ["m", "Средние"], ["l", "Крупные"]];
function screenSizes(face) { return screenView.data?.face_sizes?.[face] || []; }
// The size a face is drawn at: the chosen one if the face has it, else its native one.
function screenSizeOf(clock, face = clock.face) { const sizes = screenSizes(face); return sizes.includes(clock.size) ? clock.size : sizes[0] || ""; }
// The chosen size stays with the clock across faces; a face without it draws its own.
function screenWithFace(clock, face) { return { ...clock, face }; }
// screen-painter renders the clock without shift; the panel moves it, as the speaker does.
function screenRenderClock(clock) { const { hide, dx, dy, ...rest } = clock; return rest; }

function screenItemNow() { return screenView.items.get(screenView.cfg?.screen) || null; }
function screenDirty() {
  const data = screenView.data, cfg = screenView.cfg;
  if (!data || !cfg) return false;
  const saved = data.config;
  return cfg.source !== saved.source || cfg.level !== saved.level || cfg.screen !== saved.screen || screenScenesKey(cfg.scenarios) !== screenScenesKey(saved.scenarios) || screenView.changed.size > 0 || screenView.deleted.size > 0;
}
function screenFromServer(data) {
  screenView.data = data;
  screenView.cfg = { source: data.config.source, level: data.config.level, screen: data.config.screen, scenarios: screenScenesFull(data.config.scenarios) };
  screenView.list = (data.screens || []).map(item => ({ ...item }));
  screenView.changed.clear(); screenView.deleted.clear();
}

async function screenLoadItem(id) {
  if (screenView.items.has(id)) return screenView.items.get(id);
  const raw = await request("/diagnostics/api/screen/item?id=" + encodeURIComponent(id));
  if (!screenView.items.has(id)) {
    screenView.items.set(id, { id: raw.id, name: raw.name, clock: screenClockFull(raw.clock), frames: (raw.picture?.frames || []).map(frame => ({ ms: frame.ms || 100, px: screenUnB64(frame.px) })) });
  }
  return screenView.items.get(id);
}
function screenSerialize(item) {
  return { id: item.id, name: item.name.trim() || "Экран", clock: { ...item.clock }, picture: { frames: item.frames.map(frame => ({ ms: frame.ms, px: screenB64(frame.px) })) } };
}

async function screenAnimation(kind, name) {
  const key = kind + ":" + name;
  if (!screenView.anims.has(key)) screenView.anims.set(key, request("/diagnostics/api/screen/animation?kind=" + encodeURIComponent(kind) + "&name=" + encodeURIComponent(name)).then(screenDecode));
  try { return await screenView.anims.get(key); } catch (error) { screenView.anims.delete(key); throw error; }
}
async function screenClockAnim(clock, level) {
  return screenDecode(await request("/diagnostics/api/screen/clock", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ clock, level }) }));
}
// One still frame of a clock (colon on, no seconds), for thumbnails.
function screenStatic(clock) {
  const still = { ...screenRenderClock(clock), colon: "steady", seconds: "none" }, key = JSON.stringify(still);
  if (!screenView.statics.has(key)) screenView.statics.set(key, screenClockAnim(still, 100).then(anim => anim.frames[0]?.px || null).catch(() => null));
  return screenView.statics.get(key);
}

// The picture with the clock on top: the brighter dot wins, like screen-painter's Compose.
function screenCompose(picture, clockPx, clock, gain = 1) {
  const out = picture ? picture.slice() : new Uint8Array(SPX);
  if (!clockPx || clock.hide) return out;
  for (let y = 0; y < SH; y++) {
    const sy = y - clock.dy;
    if (sy < 0 || sy >= SH) continue;
    for (let x = 0; x < SW; x++) {
      const sx = x - clock.dx;
      if (sx < 0 || sx >= SW) continue;
      const v = clockPx[sy * SW + sx] * gain;
      if (v > out[y * SW + x]) out[y * SW + x] = v;
    }
  }
  return out;
}
function screenClockBox(clockPx, clock) {
  if (!clockPx || clock.hide) return null;
  let x0 = SW, y0 = SH, x1 = -1, y1 = -1;
  for (let y = 0; y < SH; y++) for (let x = 0; x < SW; x++) {
    if (clockPx[y * SW + x] < 40) continue;
    x0 = Math.min(x0, x + clock.dx); x1 = Math.max(x1, x + clock.dx); y0 = Math.min(y0, y + clock.dy); y1 = Math.max(y1, y + clock.dy);
  }
  return x1 < 0 ? null : { x0, y0, x1, y1 };
}

// ---------- drawing ----------

function screenLayout(width, height, w = SW, h = SH) {
  const cell = Math.min(width / w, height / h);
  return { cell, ox: (width - cell * w) / 2, oy: (height - cell * h) / 2 };
}
// Draws the matrix as LEDs behind fabric: dim unlit dots, lit dots with a soft halo.
function screenDrawPx(canvas, px, options = {}) {
  const dpr = window.devicePixelRatio || 1, width = canvas.clientWidth, height = canvas.clientHeight;
  if (!width || !height) return;
  if (canvas.width !== Math.round(width * dpr) || canvas.height !== Math.round(height * dpr)) { canvas.width = Math.round(width * dpr); canvas.height = Math.round(height * dpr); }
  const ctx = canvas.getContext("2d"), w = options.w || SW, h = options.h || SH;
  const { cell, ox, oy } = screenLayout(canvas.width, canvas.height, w, h), gain = (options.level ?? 100) / 100;
  ctx.clearRect(0, 0, canvas.width, canvas.height);
  const r = cell * (options.dot ?? 0.36), at = (x, y, radius) => { ctx.beginPath(); ctx.arc(ox + (x + .5) * cell, oy + (y + .5) * cell, radius, 0, Math.PI * 2); ctx.fill(); };
  ctx.fillStyle = "rgba(255,255,255,0.055)";
  for (let y = 0; y < h; y++) for (let x = 0; x < w; x++) at(x, y, r);
  if (px) {
    for (let pass = options.glow ? 0 : 1; pass < 2; pass++) {
      for (let y = 0; y < h; y++) for (let x = 0; x < w; x++) {
        const v = px[y * w + x] / 255 * gain;
        if (v < 0.02) continue;
        ctx.fillStyle = pass ? `rgba(255,248,236,${Math.min(1, .15 + v * .85)})` : `rgba(255,240,220,${v * .16})`;
        at(x, y, pass ? r : r * 2.1);
      }
    }
  }
  ctx.lineWidth = Math.max(1, dpr * 1.2);
  if (options.box) {
    const b = options.box;
    ctx.strokeStyle = "rgba(130,214,210,.85)"; ctx.setLineDash([4 * dpr, 3 * dpr]);
    ctx.strokeRect(ox + b.x0 * cell + 1, oy + b.y0 * cell + 1, (b.x1 - b.x0 + 1) * cell - 2, (b.y1 - b.y0 + 1) * cell - 2);
    ctx.setLineDash([]);
  }
  if (options.hover) {
    ctx.strokeStyle = "rgba(130,214,210,.95)";
    ctx.beginPath(); ctx.arc(ox + (options.hover.x + .5) * cell, oy + (options.hover.y + .5) * cell, cell * .46, 0, Math.PI * 2); ctx.stroke();
  }
}
function screenDraw(canvas, anim, now, options = {}) {
  screenDrawPx(canvas, screenFrameAt(anim, now)?.px || null, { ...options, w: anim?.w, h: anim?.h });
}
function screenPaintLater(canvas, px) { requestAnimationFrame(() => screenDrawPx(canvas, px, { dot: .4 })); }

function screenTick(now) {
  if (state.page !== "screen") { screenView.raf = 0; return; }
  const canvas = byId("screen-canvas"), cfg = screenView.cfg;
  if (!cfg || cfg.source !== "mine" || screenView.view !== "edit") screenDraw(canvas, screenView.stage?.anim, now, { glow: true });
  else {
    const item = screenItemNow();
    if (!item) screenDrawPx(canvas, null);
    else {
      const playing = screenView.playing, editing = !playing && screenView.tool !== "clock";
      const picture = playing ? screenFrameAt({ frames: item.frames, total: item.frames.reduce((sum, frame) => sum + frame.ms, 0) || 1 }, now - screenView.playStart)?.px : item.frames[screenView.frame]?.px;
      const clockPx = screenFrameAt(screenView.clock, now)?.px || null;
      screenDrawPx(canvas, screenCompose(picture, clockPx, item.clock, editing ? .45 : 1), {
        glow: true, level: cfg.level, hover: editing ? screenView.hover : null,
        box: !playing && screenView.tool === "clock" ? screenClockBox(clockPx, item.clock) : null
      });
    }
  }
  for (const tile of screenView.tiles) if (tile.visible && tile.anim) screenDraw(tile.canvas, tile.anim, now, { dot: .4 });
  if (screenView.clockPop) screenPlacePop();
  screenView.raf = requestAnimationFrame(screenTick);
}
function screenRun() { if (!screenView.raf) screenView.raf = requestAnimationFrame(screenTick); }

// The stage keeps a live clock: re-render when the settings change and every 30 s.
function screenRefreshClock() {
  window.clearTimeout(screenView.clockTimer);
  const item = screenItemNow();
  if (!item) return;
  const clock = screenRenderClock(item.clock), key = JSON.stringify(clock);
  const load = async () => {
    try {
      const anim = await screenClockAnim(clock, 100);
      const current = screenItemNow();
      if (!current || JSON.stringify(screenRenderClock(current.clock)) !== key) return;
      screenView.clock = anim; screenView.clockKey = key; screenView.clockError = "";
    } catch (error) {
      screenView.clock = null; screenView.clockKey = "";
      screenView.clockError = error.message.includes("not installed") ? "Часы появятся в предпросмотре, когда на колонке будет screen-painter" : error.message;
    }
    screenCaption();
    if (state.page === "screen" && screenView.clockKey === key) screenView.clockTimer = window.setTimeout(load, 30000);
  };
  load();
}

// ---------- editing ----------

function screenSnapshot(item) { return { id: item.id, frames: item.frames.slice(), clock: { ...item.clock }, frame: screenView.frame }; }
function screenRemember(item) {
  screenView.undo.push(screenSnapshot(item));
  if (screenView.undo.length > 100) screenView.undo.shift();
  screenView.redo = [];
}
function screenRestore(from, to) {
  const entry = from.pop();
  if (!entry) return;
  const item = screenView.items.get(entry.id);
  if (!item) return;
  to.push(screenSnapshot(item));
  item.frames = entry.frames; item.clock = entry.clock;
  screenView.frame = Math.max(0, Math.min(entry.frame, item.frames.length - 1));
  screenView.playing = false;
  screenView.changed.add(item.id);
  screenRefreshClock(); renderScreen();
}

// Marks the current screen as edited and refreshes what shows it.
function screenTouched(item, structure = false) {
  screenView.changed.add(item.id);
  const entry = screenView.list.find(s => s.id === item.id);
  if (entry) { entry.name = item.name; entry.frames = item.frames.length; }
  if (structure) renderScreenFrames();
  else {
    const thumb = byId("screen-frames").querySelector(`[data-frame="${screenView.frame}"] canvas`);
    if (thumb && item.frames[screenView.frame]) screenDrawPx(thumb, item.frames[screenView.frame].px, { dot: .4 });
  }
  screenDrawCard(item.id);
  screenToolState(); screenSaveBar(); screenCaption();
}

function screenCell(event) {
  const rect = byId("screen-canvas").getBoundingClientRect(), { cell, ox, oy } = screenLayout(rect.width, rect.height);
  const x = Math.floor((event.clientX - rect.left - ox) / cell), y = Math.floor((event.clientY - rect.top - oy) / cell);
  return { x, y, inside: x >= 0 && x < SW && y >= 0 && y < SH };
}
function screenEditable() { return screenView.cfg?.source === "mine" && screenView.view === "edit" && !screenView.playing ? screenItemNow() : null; }

function screenPaint(item, x, y, value) {
  const frame = item.frames[screenView.frame];
  if (frame && x >= 0 && x < SW && y >= 0 && y < SH) frame.px[y * SW + x] = value;
}
function screenLine(item, from, to, value) {
  let { x, y } = from;
  const dx = Math.abs(to.x - x), dy = -Math.abs(to.y - y), sx = x < to.x ? 1 : -1, sy = y < to.y ? 1 : -1;
  let err = dx + dy;
  for (;;) {
    screenPaint(item, x, y, value);
    if (x === to.x && y === to.y) break;
    const e2 = 2 * err;
    if (e2 >= dy) { err += dy; x += sx; }
    if (e2 <= dx) { err += dx; y += sy; }
  }
}

function screenPointerDown(event) {
  const item = screenEditable(), cell = screenCell(event);
  if (!item || !cell.inside || (event.button !== 0 && event.button !== 2)) return;
  event.preventDefault();
  byId("screen-canvas").setPointerCapture(event.pointerId);
  if (screenView.tool === "clock") {
    if (item.clock.hide) { message("screen-message", "Часы спрятаны. Включите их справа, в разделе «Часы»."); return; }
    screenRemember(item);
    const box = screenClockBox(screenFrameAt(screenView.clock, performance.now())?.px || null, item.clock);
    const onClock = Boolean(box) && cell.x >= box.x0 - 1 && cell.x <= box.x1 + 1 && cell.y >= box.y0 - 1 && cell.y <= box.y1 + 1;
    screenView.stroke = { kind: "clock", x: cell.x, y: cell.y, dx: item.clock.dx, dy: item.clock.dy, moved: false, onClock };
    return;
  }
  screenRemember(item);
  let structure = false;
  if (!item.frames.length) { item.frames.push({ ms: 1000, px: new Uint8Array(SPX) }); screenView.frame = 0; structure = true; }
  const frame = item.frames[screenView.frame];
  item.frames[screenView.frame] = { ms: frame.ms, px: frame.px.slice() }; // the undo copy keeps the old dots
  const value = screenView.tool === "eraser" || event.button === 2 ? 0 : screenView.level;
  screenView.stroke = { kind: "paint", value, last: cell };
  screenPaint(item, cell.x, cell.y, value);
  if (structure) screenTouched(item, true);
}
function screenPointerMove(event) {
  const cell = screenCell(event), stroke = screenView.stroke, item = screenItemNow();
  screenView.hover = cell.inside && screenEditable() ? cell : null;
  if (!stroke || !item) return;
  if (stroke.kind === "paint") { screenLine(item, stroke.last, cell, stroke.value); stroke.last = cell; return; }
  const dx = screenClamp(stroke.dx + cell.x - stroke.x, -24, 24), dy = screenClamp(stroke.dy + cell.y - stroke.y, -15, 15);
  if (dx !== item.clock.dx || dy !== item.clock.dy) {
    item.clock.dx = dx; item.clock.dy = dy; stroke.moved = true;
    if (screenView.clockPop) { screenView.clockPop = false; renderScreenClockPop(); }
  }
}
function screenPointerUp() {
  const stroke = screenView.stroke, item = screenItemNow();
  screenView.stroke = null;
  if (!stroke || !item) return;
  if (stroke.kind === "clock") {
    if (!stroke.moved) {
      // A click without dragging: on the clock opens its look, elsewhere closes it.
      screenView.undo.pop();
      screenView.clockPop = stroke.onClock;
      renderScreenClockPop(); screenToolState();
      return;
    }
    renderScreenInspector();
  }
  screenTouched(item);
}

function screenFrameOp(op) {
  const item = screenEditable();
  if (!item) return;
  const frames = item.frames, i = screenView.frame, limit = screenLimit("frames");
  if ((op === "add" || op === "copy") && frames.length >= limit) { message("screen-message", `В экране не больше ${limit} кадров.`, true); return; }
  screenRemember(item);
  const current = frames[i];
  if (op === "add") { frames.splice(frames.length ? i + 1 : 0, 0, { ms: current?.ms || 100, px: new Uint8Array(SPX) }); screenView.frame = frames.length > 1 ? i + 1 : 0; }
  if (op === "copy" && current) { frames.splice(i + 1, 0, { ms: current.ms, px: current.px.slice() }); screenView.frame = i + 1; }
  if (op === "delete" && current) { frames.splice(i, 1); screenView.frame = Math.max(0, Math.min(i, frames.length - 1)); }
  if (op === "left" && i > 0) { [frames[i - 1], frames[i]] = [frames[i], frames[i - 1]]; screenView.frame = i - 1; }
  if (op === "right" && i < frames.length - 1) { [frames[i + 1], frames[i]] = [frames[i], frames[i + 1]]; screenView.frame = i + 1; }
  if (op === "clear" && current) frames[i] = { ms: current.ms, px: new Uint8Array(SPX) };
  screenTouched(item, true);
}
function screenSetMS(all) {
  const item = screenEditable(), input = byId("screen-frame-ms");
  if (!item || !item.frames.length) return;
  const ms = screenClamp(input.value, 20, 60000);
  input.value = ms;
  screenRemember(item);
  item.frames = item.frames.map((frame, index) => all || index === screenView.frame ? { ms, px: frame.px } : frame);
  screenTouched(item, true);
}
function screenPlay() {
  const item = screenItemNow();
  if (!item || item.frames.length < 2) return;
  screenView.playing = !screenView.playing; screenView.playStart = performance.now();
  screenToolState(); screenCaption(); renderScreenClockPop();
}

function screenEditClock(change) {
  const item = screenItemNow();
  if (!item) return;
  screenRemember(item);
  change(item.clock);
  screenRefreshClock(); renderScreenInspector(); renderScreenClockPop(); screenTouched(item);
}

// Clock look controls, shared by the popover on the stage and the side panel.
function screenChoice(label, value, options, pick, className) {
  const group = element("div", className); group.setAttribute("role", "group"); group.setAttribute("aria-label", label);
  for (const [id, text, disabled] of options) {
    const button = element("button", "", text); button.type = "button"; button.disabled = Boolean(disabled);
    button.setAttribute("aria-pressed", String(value === id));
    button.addEventListener("click", () => { if (value !== id) pick(id); });
    group.append(button);
  }
  return group;
}
function screenClockControls(clock, className) {
  const sizes = screenSizes(clock.face);
  return {
    size: sizes.length ? screenChoice("Размер", screenSizeOf(clock), screenSizeNames.map(([id, text]) => [id, text, !sizes.includes(id)]), id => screenEditClock(c => { c.size = id; }), className) : null,
    hour: screenChoice("Формат", clock.hour24 ? "24" : "12", [["24", "24 часа"], ["12", "12 часов"]], id => screenEditClock(c => { c.hour24 = id === "24"; }), className),
    colon: screenChoice("Двоеточие", clock.colon, [["blink", "Мигает"], ["steady", "Горит"], ["off", "Нет"]], id => screenEditClock(c => { c.colon = id; }), className),
    seconds: screenChoice("Секунды", clock.seconds, [["none", "Нет"], ["bar", "Полоска"], ["dot", "Бегущая точка"]], id => screenEditClock(c => { c.seconds = id; }), className)
  };
}
function screenFaceGrid(clock, className) {
  const grid = element("div", className); grid.setAttribute("role", "group"); grid.setAttribute("aria-label", "Циферблат");
  for (const face of screenView.data.faces || Object.keys(screenFaceNames)) {
    const button = element("button", "screen-face"); button.type = "button"; button.setAttribute("aria-pressed", String(clock.face === face));
    const canvas = element("canvas"); canvas.setAttribute("aria-hidden", "true");
    button.append(canvas, element("span", "", screenFaceNames[face] || face));
    button.addEventListener("click", () => { if (clock.face !== face) screenEditClock(c => Object.assign(c, screenWithFace(c, face))); });
    grid.append(button);
    screenStatic(screenWithFace(clock, face)).then(px => screenPaintLater(canvas, px));
  }
  return grid;
}

// The clock's look in a popover next to the clock, opened by a click on it.
function renderScreenClockPop() {
  const host = byId("screen-clock-pop"), item = screenItemNow();
  const open = screenView.clockPop && Boolean(item) && !item.clock.hide && Boolean(screenEditable()) && screenView.tool === "clock";
  host.hidden = !open;
  delete host.dataset.key;
  if (!open) { host.replaceChildren(); host.dataset.place = ""; return; }
  const clock = item.clock, head = element("div", "screen-pop-head");
  const close = element("button", "screen-pop-close", "×"); close.type = "button"; close.setAttribute("aria-label", "Закрыть");
  close.addEventListener("click", () => { screenView.clockPop = false; renderScreenClockPop(); });
  head.append(element("strong", "", "Вид часов"), close);
  const controls = screenClockControls(clock, "screen-pop-seg");
  const row = (label, control) => { const line = element("div", "screen-pop-row"); line.append(element("span", "", label), control); return line; };
  host.replaceChildren(head, screenFaceGrid(clock, "screen-pop-faces"),
    controls.size ? row("Размер", controls.size) : element("p", "screen-pop-note", "У этого циферблата один размер."),
    row("Формат", controls.hour), row("Двоеточие", controls.colon), row("Секунды", controls.seconds));
  screenPlacePop();
}
// Keeps the popover next to the clock: under it, or above when the clock is low.
function screenPlacePop() {
  const host = byId("screen-clock-pop"), item = screenItemNow();
  if (host.hidden || !item) return;
  const canvas = byId("screen-canvas"), stage = canvas.parentElement;
  const box = screenClockBox(screenFrameAt(screenView.clock, performance.now())?.px || null, item.clock);
  if (!box) return;
  const { cell, ox, oy } = screenLayout(canvas.clientWidth, canvas.clientHeight);
  const left0 = canvas.offsetLeft + ox, top0 = canvas.offsetTop + oy;
  // Under the clock when it fits in the window, else above when that fits, else where there is more room.
  const rect = canvas.getBoundingClientRect(), height = host.offsetHeight + 16;
  const roomBelow = window.innerHeight - (rect.top + oy + (box.y1 + 1) * cell), roomAbove = rect.top + oy + box.y0 * cell;
  const centre = left0 + (box.x0 + box.x1 + 1) / 2 * cell, below = roomBelow >= height || (roomAbove < height && roomBelow >= roomAbove);
  const width = host.offsetWidth, x = Math.max(8, Math.min(stage.clientWidth - width - 8, centre - width / 2));
  const y = below ? top0 + (box.y1 + 1) * cell + 12 : top0 + box.y0 * cell - 12;
  const place = below ? "below" : "above", key = [Math.round(x), Math.round(y), place, Math.round(centre - x)].join();
  if (host.dataset.key === key) return;
  host.dataset.key = key; host.dataset.place = place;
  host.style.left = x + "px"; host.style.top = y + "px";
  host.style.setProperty("--arrow", Math.max(16, Math.min(width - 16, centre - x)) + "px");
}

function screenNewID() { return "s" + Date.now().toString(36) + Math.random().toString(36).slice(2, 5); }
function screenAddItem(name, clock, frames) {
  if (screenView.list.length >= screenLimit("screens")) { message("screen-message", `Своих экранов может быть до ${screenLimit("screens")}. Удалите ненужный.`, true); return null; }
  const id = screenNewID(), item = { id, name: name.trim().slice(0, 40) || "Экран", clock: screenClockFull(clock), frames };
  screenView.items.set(id, item);
  screenView.list.push({ id, name: item.name, clock: item.clock, frames: frames.length });
  screenView.changed.add(id);
  Object.assign(screenView.cfg, { source: "mine", screen: id });
  Object.assign(screenView, { view: "edit", frame: 0, playing: false, undo: [], redo: [], clockPop: false });
  screenRefreshClock(); renderScreen();
  return item;
}
async function screenSelect(id) {
  Object.assign(screenView, { view: "edit", frame: 0, playing: false, undo: [], redo: [], clockPop: false });
  screenView.cfg.screen = id;
  renderScreen();
  try { await screenLoadItem(id); } catch (error) { message("screen-message", error.message, true); return; }
  if (screenView.cfg.screen !== id) return;
  screenRefreshClock(); renderScreen();
}
function screenDelete() {
  const id = screenView.cfg.screen, list = screenView.list;
  if (list.length < 2) return;
  const index = list.findIndex(item => item.id === id);
  list.splice(index, 1);
  screenView.items.delete(id); screenView.changed.delete(id);
  if ((screenView.data.screens || []).some(item => item.id === id)) screenView.deleted.add(id);
  message("screen-message", "Экран удалён. Вернуть его можно кнопкой «Отменить правки», пока не сохранили.");
  screenSelect(list[Math.min(index, list.length - 1)].id);
}

async function screenImportImage(file) {
  try {
    const anim = screenDecode(await request("/diagnostics/api/screen/import", { method: "POST", headers: { "Content-Type": file.type || "application/octet-stream" }, body: file }, 60000));
    let item = screenEditable();
    const base = file.name.replace(/\.[^.]+$/, "");
    if (!item) item = screenAddItem(base, screenView.data.defaults?.clock, []);
    if (!item) return;
    const room = screenLimit("frames") - item.frames.length, frames = anim.frames.slice(0, Math.max(0, room)).map(frame => ({ ms: screenClamp(frame.ms, 20, 60000), px: frame.px }));
    if (!frames.length) { message("screen-message", `В экране уже ${screenLimit("frames")} кадров, места нет.`, true); return; }
    screenRemember(item);
    const at = item.frames.length ? screenView.frame + 1 : 0;
    item.frames.splice(at, 0, ...frames);
    screenView.frame = at;
    const left = anim.frames.length - frames.length + anim.trimmed;
    message("screen-message", (frames.length === 1 ? "Картинка добавлена" : `Добавлено кадров: ${frames.length}`) + (at ? " после текущего кадра" : "") + (left ? `. Не поместилось: ${left}` : "") + ". Отменить — Ctrl+Z.");
    screenTouched(item, true);
  } catch (error) { message("screen-message", "Картинку не удалось загрузить: " + error.message, true); }
}
async function screenImportFile(file) {
  let data;
  try { data = JSON.parse(await file.text()); } catch (_) { message("screen-message", "Это не файл экрана: внутри не JSON.", true); return; }
  if (data?.format !== screenFileFormat || data.version !== 1) { message("screen-message", "Это не файл экрана Bridge.", true); return; }
  const raw = Array.isArray(data.picture?.frames) ? data.picture.frames : [];
  let frames;
  try { frames = raw.map(frame => ({ ms: screenClamp(frame.ms || 100, 20, 60000), px: screenUnB64(frame.px) })); } catch (_) { frames = null; }
  if (!frames || frames.some(frame => frame.px.length !== SPX)) { message("screen-message", "В файле есть кадр не 25×16.", true); return; }
  const limit = screenLimit("frames"), item = screenAddItem(String(data.name || file.name.replace(/\.json$/i, "")), data.clock || {}, frames.slice(0, limit));
  if (item) message("screen-message", `Экран «${item.name}» загружен` + (frames.length > limit ? `, лишние кадры отброшены: ${frames.length - limit}` : "") + ".");
}
function screenExport() {
  const item = screenItemNow();
  if (!item) return;
  const { id, ...body } = screenSerialize(item);
  const url = URL.createObjectURL(new Blob([JSON.stringify({ format: screenFileFormat, version: 1, ...body }, null, 1)], { type: "application/json" }));
  const link = element("a");
  link.href = url; link.download = (item.name.replace(/[\\/:*?"<>|]+/g, " ").trim() || "screen") + ".json";
  document.body.append(link); link.click(); link.remove();
  window.setTimeout(() => URL.revokeObjectURL(url), 2000);
}
function screenMakeFromStage() {
  const stage = screenView.stage, anim = stage?.anim;
  if (!anim) return;
  if (anim.w !== SW || anim.h !== SH) { message("screen-message", "Эта анимация не 25×16, её нельзя взять за основу.", true); return; }
  const limit = screenLimit("frames"), frames = anim.frames.slice(0, limit).map(frame => ({ ms: screenClamp(frame.ms, 20, 60000), px: frame.px.slice() }));
  const item = screenAddItem((stage.name || "").split("/").pop() || "Анимация", { ...screenView.data.defaults?.clock, hide: true }, frames);
  if (item) message("screen-message", `Готово: свой экран «${item.name}» из ${frames.length} кадр.` + (anim.frames.length > limit ? ` Взяты первые ${limit}.` : "") + " Часы на нём спрятаны, включить их можно справа.");
}

// ---------- stage: Yandex pictures ----------

function screenShowAnim(kind, name, label) {
  const stage = { kind, name: label, anim: null, label: label + ": загружаем…" };
  Object.assign(screenView, { stage, view: "anim", playing: false });
  renderScreen();
  screenAnimation(kind, name).then(anim => {
    if (screenView.stage !== stage) return;
    stage.anim = anim;
    stage.label = label + " — " + anim.frames.length + " кадр." + (anim.frames.length > 1 ? ", " + (anim.total / 1000).toFixed(1).replace(".", ",") + " с" : "");
    renderScreen();
  }).catch(error => { if (screenView.stage === stage) { stage.label = label + ": " + error.message; screenCaption(); } });
}
function screenCaption() {
  const cfg = screenView.cfg, item = screenItemNow();
  let text = "";
  if (!cfg) text = "";
  else if (cfg.source !== "mine" || screenView.view !== "edit") text = screenView.stage?.label || "Нажмите на картинку ниже, чтобы посмотреть её здесь.";
  else if (!item) text = "Загружаем экран…";
  else {
    const n = item.frames.length, total = item.frames.reduce((sum, frame) => sum + frame.ms, 0);
    if (screenView.playing) text = `«${item.name}»: ${n} кадр. по кругу, ${(total / 1000).toFixed(1).replace(".", ",")} с`;
    else if (!n) text = `«${item.name}»: только часы. Рисуйте прямо на экране — появится картинка`;
    else text = `«${item.name}»: кадр ${screenView.frame + 1} из ${n}, ${item.frames[screenView.frame].ms} мс`;
    if (!screenView.playing) {
      if (screenView.tool === "clock") text += item.clock.hide ? " · часы спрятаны" : " · тащите часы мышью, щелчок по ним — выбрать вид";
      else if (n) text += " · правая кнопка мыши стирает";
    }
    if (screenView.clockError && !item.clock.hide) text += ". " + screenView.clockError;
  }
  byId("screen-caption").textContent = text;
}

// ---------- inspector ----------

function screenSeg(label, value, options, set) {
  const part = element("div", "ring-part");
  if (label) part.append(element("h4", "", label));
  const group = element("div", "ring-seg"); group.setAttribute("role", "group"); group.setAttribute("aria-label", label || options.map(o => o[1]).join(" / "));
  for (const [id, text] of options) {
    const button = element("button", "", text); button.type = "button"; button.setAttribute("aria-pressed", String(value === id));
    button.addEventListener("click", () => { if (value !== id) set(id); });
    group.append(button);
  }
  part.append(group);
  return part;
}
// ---------- scenarios ----------

// What the screen shows while the speaker is busy with something of its own.
// With my clock on, the speaker keeps our endless picture and never switches to
// its music waves or timer countdown, so by default the screen goes back to Yandex.
const screenScenes = [
  { id: "music", title: "Играет музыка", modes: [["yandex", "Волны Яндекса"], ["clock", "Мои часы"], ["off", "Тёмный экран"]], soon: "Свой экран из библиотеки" },
  { id: "timer", title: "Идёт или звенит таймер", modes: [["yandex", "Отсчёт Яндекса"], ["clock", "Мои часы"], ["off", "Тёмный экран"]] }
];
const screenSceneDefaults = { music: "yandex", timer: "yandex" };
function screenScenesFull(raw) {
  const out = { ...screenSceneDefaults };
  for (const key of Object.keys(out)) if (["yandex", "clock", "off"].includes(raw?.[key])) out[key] = raw[key];
  return out;
}
function screenScenesKey(raw) { const full = screenScenesFull(raw); return Object.keys(full).map(key => key + "=" + full[key]).join(); }

function screenLiveText(live, scenarios) {
  if (!live) return "";
  const until = live.timer_until ? new Date(live.timer_until) : null;
  const where = { yandex: "экран у Яндекса", clock: "на экране мои часы", off: "экран тёмный" };
  if (until && until > Date.now() && until.getFullYear() > 2000) return "Сейчас идёт таймер — " + where[scenarios.timer] + ".";
  if (live.music) return "Сейчас играет музыка — " + where[scenarios.music] + ".";
  return "";
}

function renderScreenScenes() {
  const box = byId("screen-scenes"), cfg = screenView.cfg;
  box.hidden = cfg.source !== "mine";
  if (box.hidden) return;
  const saved = screenScenesFull(screenView.data.config.scenarios);
  const parts = screenScenes.map(scene => {
    const part = screenSeg(scene.title, cfg.scenarios[scene.id], scene.modes, mode => { cfg.scenarios[scene.id] = mode; renderScreenScenes(); screenSaveBar(); });
    if (scene.soon) {
      const soon = element("button", "", scene.soon + " — скоро"); soon.type = "button"; soon.disabled = true;
      part.querySelector(".ring-seg").append(soon);
    }
    return part;
  });
  const ai = screenSeg("Отвечает нейросеть", "", [], () => {});
  const aiSoon = element("button", "", "Свой экран, пока ChatGPT думает и отвечает — скоро"); aiSoon.type = "button"; aiSoon.disabled = true;
  ai.querySelector(".ring-seg").append(aiSoon);
  const live = screenLiveText(screenView.data.live, saved);
  const idle = screenView.data.live?.quiet ? "" : "Сейчас колонка ничем не занята — на экране мои часы.";
  const note = element("p", "muted small screen-scenes-live", live || idle);
  note.setAttribute("role", "status");
  byId("screen-scenes-list").replaceChildren(...parts, ai);
  byId("screen-scenes-live").replaceChildren(note);
}

// Keeps the «сейчас» line fresh without touching unsaved edits.
async function screenPollLive() {
  if (state.page !== "screen" || document.hidden || !screenView.data || screenView.cfg?.source !== "mine") return;
  try {
    const data = await request("/diagnostics/api/screen");
    screenView.data.live = data.live;
    renderScreenScenes();
  } catch (_) { /* the next tick tries again */ }
}

function screenSmallButton(text, onClick, disabled = false) {
  const button = element("button", "", text); button.type = "button"; button.disabled = disabled;
  button.addEventListener("click", onClick);
  return button;
}

async function screenDrawCard(id) {
  const canvas = byId("screen-inspector").querySelector(`[data-screen="${CSS.escape(id)}"] canvas`);
  if (!canvas) return;
  const item = screenView.items.get(id), entry = screenView.list.find(s => s.id === id);
  const clock = item ? item.clock : screenClockFull(entry?.clock);
  const picture = item ? (item.frames.find(frame => frame.px.some(v => v > 0)) || item.frames[0])?.px : entry?.thumb ? screenUnB64(entry.thumb) : null;
  const clockPx = clock.hide ? null : await screenStatic(clock);
  screenPaintLater(canvas, screenCompose(picture, clockPx, clock));
}

function renderScreenInspector() {
  const host = byId("screen-inspector"), cfg = screenView.cfg;
  if (cfg.source !== "mine") {
    const part = element("div", "ring-part");
    part.append(element("h4", "", "Часы Яндекса"),
      element("p", "ring-note screen-lead", "Время, погоду и анимации Алисы рисует сам Яндекс. Их вид настраивается в приложении «Дом с Алисой», в настройках колонки, а не здесь."),
      element("p", "ring-note", "Ниже — картинки, которые Яндекс уже показывал, и встроенные анимации колонки. Любую можно взять за основу своего экрана."),
      element("p", "ring-note", "Свои часы, картинки и анимации — в «Моих экранах» сверху."));
    host.replaceChildren(part);
    return;
  }
  const item = screenItemNow(), parts = [];

  const library = element("div", "ring-part");
  library.append(element("h4", "", "Мои экраны"));
  const grid = element("div", "screen-faces screen-cards"); grid.setAttribute("role", "group"); grid.setAttribute("aria-label", "Мои экраны");
  for (const entry of screenView.list) {
    const button = element("button", "screen-face"); button.type = "button"; button.dataset.screen = entry.id;
    button.setAttribute("aria-pressed", String(entry.id === cfg.screen));
    const canvas = element("canvas"); canvas.setAttribute("aria-hidden", "true");
    const name = screenView.items.get(entry.id)?.name ?? entry.name;
    button.append(canvas, element("span", "", name));
    button.title = name;
    button.addEventListener("click", () => { if (entry.id !== screenView.cfg.screen) screenSelect(entry.id); });
    grid.append(button);
  }
  const add = element("button", "screen-face screen-add"); add.type = "button";
  add.append(element("b", "", "+"), element("span", "", "Новый экран"));
  add.disabled = screenView.list.length >= screenLimit("screens");
  add.addEventListener("click", () => screenAddItem("Экран " + (screenView.list.length + 1), screenView.data.defaults?.clock, []));
  grid.append(add);
  library.append(grid);
  parts.push(library);

  if (item) {
    const edit = element("div", "ring-part");
    const label = element("label", "screen-name"), input = element("input");
    input.id = "screen-name"; input.maxLength = 40; input.value = item.name; input.autocomplete = "off";
    label.append(element("span", "", "Название"), input);
    input.addEventListener("input", () => {
      item.name = input.value;
      const card = byId("screen-inspector").querySelector(`[data-screen="${CSS.escape(item.id)}"] span`);
      if (card) card.textContent = input.value;
      screenTouched(item);
    });
    input.addEventListener("change", () => { if (!input.value.trim()) { input.value = item.name = "Экран"; screenTouched(item); } });
    const actions = element("div", "screen-actions");
    actions.append(
      screenSmallButton("Загрузить картинку", () => byId("screen-file-image").click()),
      screenSmallButton("Загрузить файл экрана", () => byId("screen-file-json").click()),
      screenSmallButton("Скачать файл экрана", screenExport),
      screenSmallButton("Удалить экран", screenDelete, screenView.list.length < 2));
    edit.append(label, actions, element("p", "ring-note", "Картинка — PNG, JPEG или GIF; GIF загружается со всеми кадрами. Лучше всего 25×16 точек: большая уменьшится целиком."));
    parts.push(edit);

    const clock = item.clock;
    parts.push(screenSeg("Часы", clock.hide ? "hide" : "show", [["show", "Показывать"], ["hide", "Спрятать"]], value => screenEditClock(c => { c.hide = value === "hide"; })));
    if (clock.hide) parts[parts.length - 1].append(element("p", "ring-note", "На экране только картинка, без времени."));
    else {
      const faces = element("div", "ring-part"), controls = screenClockControls(clock, "ring-seg");
      faces.append(element("h4", "", "Циферблат"), screenFaceGrid(clock, "screen-faces"));
      const part = (label, control) => { const node = element("div", "ring-part"); node.append(element("h4", "", label), control); return node; };
      const size = controls.size ? part("Размер", controls.size) : null;
      const place = element("div", "ring-part");
      place.append(element("h4", "", "Положение"));
      const where = [clock.dx ? (clock.dx > 0 ? "вправо " : "влево ") + Math.abs(clock.dx) : "", clock.dy ? (clock.dy > 0 ? "вниз " : "вверх ") + Math.abs(clock.dy) : ""].filter(Boolean).join(", ");
      place.append(element("p", "ring-note screen-lead", "Выберите «Часы» над экраном и перетащите их мышью." + (where ? " Сейчас сдвинуты " + where + "." : "")));
      const row = element("div", "screen-actions");
      row.append(screenSmallButton("Вернуть на место", () => screenEditClock(c => { c.dx = 0; c.dy = 0; c.align = "center"; }), !clock.dx && !clock.dy && clock.align === "center"));
      place.append(row);
      parts.push(faces, ...(size ? [size] : []), part("Формат времени", controls.hour), part("Двоеточие", controls.colon), part("Секунды", controls.seconds), place);
    }
  }
  host.replaceChildren(...parts);
  for (const entry of screenView.list) screenDrawCard(entry.id);
}

// ---------- frames strip ----------

function renderScreenFrames() {
  const host = byId("screen-frames"), item = screenItemNow();
  const frames = item?.frames || [];
  byId("screen-frames-count").textContent = frames.length ? frames.length + " из " + screenLimit("frames") : "";
  if (!frames.length) {
    host.replaceChildren(element("p", "screen-frames-empty", "Картинки пока нет: только часы. Нарисуйте что-нибудь на экране, загрузите картинку или добавьте кадр."));
  } else {
    host.replaceChildren(...frames.map((frame, index) => {
      const button = element("button", "screen-frame"); button.type = "button"; button.dataset.frame = index;
      button.setAttribute("aria-pressed", String(index === screenView.frame));
      button.setAttribute("aria-label", `Кадр ${index + 1}, ${frame.ms} мс`);
      const canvas = element("canvas"); canvas.setAttribute("aria-hidden", "true");
      button.append(canvas, element("small", "", String(index + 1)));
      button.addEventListener("click", () => { screenView.frame = index; screenView.playing = false; renderScreenFrames(); screenToolState(); screenCaption(); });
      screenPaintLater(canvas, frame.px);
      return button;
    }));
    host.querySelector('[aria-pressed="true"]')?.scrollIntoView({ block: "nearest", inline: "nearest" });
  }
  screenToolState();
}

function screenToolState() {
  const item = screenItemNow(), frames = item?.frames || [], i = screenView.frame, playing = screenView.playing;
  for (const button of byId("screen-tools").querySelectorAll("[data-tool]")) { button.setAttribute("aria-pressed", String(button.dataset.tool === screenView.tool)); button.disabled = playing; }
  for (const button of byId("screen-tools").querySelectorAll("[data-level]")) { button.setAttribute("aria-pressed", String(Number(button.dataset.level) === screenView.level && screenView.tool === "brush")); button.disabled = playing; }
  byId("screen-undo").disabled = playing || !screenView.undo.length;
  byId("screen-redo").disabled = playing || !screenView.redo.length;
  const full = frames.length >= screenLimit("frames");
  const set = (id, disabled) => { byId(id).disabled = playing || disabled; };
  set("screen-frame-add", full); set("screen-frame-copy", !frames.length || full); set("screen-frame-delete", !frames.length);
  set("screen-frame-left", i <= 0); set("screen-frame-right", i >= frames.length - 1); set("screen-frame-clear", !frames.length);
  set("screen-frame-ms", !frames.length); set("screen-frame-ms-all", frames.length < 2);
  if (document.activeElement !== byId("screen-frame-ms")) byId("screen-frame-ms").value = frames[i]?.ms || "";
  const play = byId("screen-play");
  play.disabled = frames.length < 2;
  play.textContent = playing ? "■ Стоп" : "▶ Проиграть";
  play.setAttribute("aria-pressed", String(playing));
  byId("screen-canvas").classList.toggle("drawing", Boolean(screenEditable()) && screenView.tool !== "clock");
  byId("screen-canvas").classList.toggle("moving", Boolean(screenEditable()) && screenView.tool === "clock");
}

// ---------- tiles: what Yandex shows, built-in animations ----------

// Tiles load their animation when they first scroll into view.
function screenTile(canvas, load) {
  const tile = { canvas, anim: null, visible: false, load, loading: false };
  screenView.tiles.add(tile);
  if (!screenView.observer) {
    screenView.observer = new IntersectionObserver(entries => {
      for (const entry of entries) {
        const found = [...screenView.tiles].find(item => item.canvas === entry.target);
        if (!found) continue;
        found.visible = entry.isIntersecting;
        if (found.visible && !found.anim && !found.loading) { found.loading = true; found.load().then(anim => { found.anim = anim; }).catch(() => { found.canvas.closest(".screen-tile")?.classList.add("missing"); }); }
      }
    });
  }
  screenView.observer.observe(canvas);
}
function screenForgetTiles(host) {
  for (const tile of [...screenView.tiles]) if (host.contains(tile.canvas)) { screenView.observer?.unobserve(tile.canvas); screenView.tiles.delete(tile); }
}
function screenTileButton(label, detail, onOpen) {
  const button = element("button", "screen-tile"); button.type = "button";
  const canvas = element("canvas"); canvas.setAttribute("aria-hidden", "true");
  const text = element("span", "screen-tile-text");
  text.append(element("strong", "", label));
  if (detail) text.append(element("small", "", detail));
  button.append(canvas, text);
  button.addEventListener("click", () => { onOpen(); document.querySelector(".screen-stage").scrollIntoView({ block: "nearest", behavior: "smooth" }); });
  return [button, canvas];
}

function renderScreenYandex() {
  const host = byId("screen-yandex"), seen = screenView.data.yandex || [];
  screenForgetTiles(host);
  byId("screen-yandex-count").textContent = seen.length ? seen.length + " " + (seen.length === 1 ? "картинка" : seen.length < 5 ? "картинки" : "картинок") : "";
  if (!seen.length) { host.replaceChildren(element("p", "muted screen-empty", "Пока пусто. Скажите «Алиса, какая погода?» или поставьте музыку на паузу — картинка появится здесь.")); return; }
  host.replaceChildren(...seen.map(item => {
    const [button, canvas] = screenTileButton(item.name, (item.count > 1 ? item.count + " раз, " : "") + "последний в " + new Date(item.last).toLocaleTimeString("ru-RU", { hour: "2-digit", minute: "2-digit" }), () => screenShowAnim("yandex", item.url, item.name));
    button.title = item.url;
    screenTile(canvas, () => screenAnimation("yandex", item.url));
    return button;
  }));
}

function renderScreenBuiltin() {
  const host = byId("screen-builtin"), names = screenView.data.builtin || [];
  screenForgetTiles(host);
  if (!names.length) { host.replaceChildren(element("p", "muted screen-empty", "Колонка не отдала список своих анимаций.")); return; }
  const groups = new Map();
  for (const name of names) {
    const parts = name.split("/"), group = parts.length > 1 ? parts[0] : "";
    if (!groups.has(group)) groups.set(group, []);
    groups.get(group).push(name);
  }
  const order = Object.keys(screenGroupNames);
  host.replaceChildren(...[...groups.entries()].sort((a, b) => order.indexOf(a[0]) - order.indexOf(b[0])).map(([group, items]) => {
    const block = element("section", "screen-group");
    block.append(element("h4", "", (screenGroupNames[group] || group) + " · " + items.length));
    const tiles = element("div", "screen-tiles");
    for (const name of items) {
      const label = name.split("/").pop().replace(/\.gif$/, "").replace(/^25x16_/, "").replaceAll("_", " ");
      const [button, canvas] = screenTileButton(label, name.includes("/") ? name.split("/").slice(1, -1).join(" / ") : "", () => screenShowAnim("builtin", name, label));
      screenTile(canvas, () => screenAnimation("builtin", name));
      tiles.append(button);
    }
    block.append(tiles);
    return block;
  }));
}

// ---------- page ----------

// screen-painter only renders: Bridge turns the screen into a GIF with it and the
// speaker draws that GIF itself (draw_led_screen).
function screenPainterText(painter) {
  if (!painter.installed) return ["Не установлен", false, "На колонке нет программы screen-painter. Экраном полностью управляет Яндекс; свои экраны появятся после её установки."];
  return ["Готов", true, ["screen-painter", painter.version].filter(Boolean).join(" ") + " собирает экран в GIF, колонка показывает его сама. Сохранённые настройки действуют сразу."];
}

function screenSaveBar() {
  const dirty = screenDirty();
  byId("screen-dirty").textContent = dirty ? "Есть несохранённые изменения" : "Нет несохранённых изменений";
  byId("screen-save").disabled = !dirty || screenView.busy;
  byId("screen-discard").disabled = !dirty || screenView.busy;
}

function renderScreen() {
  const data = screenView.data, cfg = screenView.cfg;
  if (!data || !cfg) return;
  const painter = data.painter || {}, [stateName, on, stateText] = screenPainterText(painter);
  const badge = byId("screen-state"); badge.textContent = stateName; badge.classList.toggle("on", on);
  const sw = data.switch || {};
  let swText = "";
  if (sw.enabled === false) swText = " Колонка сообщает, что экран Яндекса выключен.";
  if (sw.error) swText += " Не удалось переключить экран Яндекса: " + sw.error;
  const quiet = { clock_off: "часы выключены голосом или в приложении", do_not_disturb: "включён режим «Не беспокоить»", night_mode: "включён ночной режим" }[data.live?.quiet];
  if (quiet && cfg.source === "mine") swText += " Сейчас мои часы погашены: " + quiet + ".";
  if (data.live?.error && cfg.source === "mine") swText += " Не удалось показать часы: " + data.live.error;
  byId("screen-state-text").textContent = stateText + swText;
  for (const button of byId("screen-source").querySelectorAll("button")) button.setAttribute("aria-pressed", String(button.dataset.source === cfg.source));
  const mine = cfg.source === "mine", editing = mine && screenView.view === "edit";
  byId("screen-tools").hidden = !editing;
  byId("screen-frames-box").hidden = !editing;
  byId("screen-stage-tools").hidden = !mine;
  byId("screen-show-note").hidden = !mine;
  const base = byId("screen-base"), anim = screenView.stage?.anim;
  base.hidden = editing || !screenView.stage;
  byId("screen-make").disabled = !anim || anim.w !== SW || anim.h !== SH;
  byId("screen-back").hidden = !mine;
  byId("screen-level").value = cfg.level; byId("screen-level-value").textContent = cfg.level + "%";
  const canShow = Boolean(painter.installed);
  byId("screen-show").disabled = !canShow || !screenItemNow();
  byId("screen-show-note").textContent = canShow ? "Колонка покажет этот экран на 8 секунд, даже если сейчас часы Яндекса." : "Показ на колонке работает, когда на ней установлен screen-painter.";
  renderScreenInspector();
  renderScreenFrames();
  renderScreenClockPop();
  renderScreenScenes();
  const problems = [data.load_error, painter.config_error ? "screen-painter не смог прочитать настройки: " + painter.config_error : ""].filter(Boolean);
  const notice = byId("screen-problem"); notice.textContent = problems.join(" "); notice.hidden = !problems.length;
  screenSaveBar(); screenCaption();
}

async function loadScreen(reportError = true) {
  try {
    const data = await request("/diagnostics/api/screen");
    if (screenDirty()) screenView.data = { ...data, config: screenView.data.config, screens: screenView.data.screens };
    else { screenFromServer(data); screenView.items.clear(); screenView.statics.clear(); }
    if (screenView.cfg.source !== "mine" && !screenView.stage && data.yandex?.length) {
      const first = data.yandex[0];
      screenShowAnim("yandex", first.url, first.name);
    }
    renderScreen(); renderScreenYandex();
    if (byId("screen-library").open) renderScreenBuiltin();
    screenRun();
    await screenLoadItem(screenView.cfg.screen);
    screenRefreshClock(); renderScreen();
  } catch (error) { if (reportError) message("screen-message", error.message, true); }
}

async function saveScreen(event) {
  event.preventDefault();
  if (!screenDirty() || screenView.busy) return;
  const cfg = screenView.cfg;
  for (const id of screenView.changed) { const item = screenView.items.get(id); if (item && !item.name.trim()) item.name = "Экран"; }
  screenView.busy = true; screenSaveBar();
  try {
    const body = { config: { source: cfg.source, level: cfg.level, screen: cfg.screen, scenarios: { ...cfg.scenarios } }, screens: [...screenView.changed].filter(id => screenView.items.has(id)).map(id => screenSerialize(screenView.items.get(id))), delete: [...screenView.deleted] };
    const data = await request("/diagnostics/api/screen", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) }, 60000);
    screenFromServer(data);
    const item = screenItemNow();
    message("screen-message", cfg.source === "mine" ? `Сохранено. Колонка показывает «${item?.name || "свой экран"}».` : "Сохранено. Экран рисует Яндекс.");
    renderScreen();
  } catch (error) { message("screen-message", error.message, true); }
  finally { screenView.busy = false; screenSaveBar(); }
}

async function screenPreviewOnSpeaker() {
  const item = screenItemNow();
  if (!item) return;
  const { picture } = screenSerialize(item);
  try {
    await request("/diagnostics/api/screen/preview", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ clock: item.clock, picture: picture.frames.length ? picture : undefined, level: screenView.cfg.level, seconds: 8 }) }, 30000);
    message("screen-message", `Колонка показывает «${item.name}» 8 секунд.`);
  } catch (error) { message("screen-message", error.message, true); }
}

function setupScreen() {
  window.setInterval(screenPollLive, 10000);
  byId("screen-form").addEventListener("submit", saveScreen);
  byId("screen-refresh").addEventListener("click", () => { message("screen-message"); screenView.anims.clear(); loadScreen(); });
  byId("screen-show").addEventListener("click", screenPreviewOnSpeaker);
  byId("screen-discard").addEventListener("click", () => {
    screenFromServer(screenView.data); screenView.items.clear();
    Object.assign(screenView, { view: "edit", frame: 0, playing: false, undo: [], redo: [] });
    message("screen-message"); loadScreen();
  });
  byId("screen-source").addEventListener("click", event => {
    const button = event.target.closest("button[data-source]");
    if (!button || !screenView.cfg) return;
    screenView.cfg.source = button.dataset.source;
    screenView.view = button.dataset.source === "mine" ? "edit" : "anim";
    screenView.playing = false;
    const seen = screenView.data.yandex || [];
    if (screenView.view === "anim" && !screenView.stage && seen.length) { screenShowAnim("yandex", seen[0].url, seen[0].name); return; }
    renderScreen();
  });
  byId("screen-level").addEventListener("input", () => { screenView.cfg.level = Number(byId("screen-level").value); byId("screen-level-value").textContent = screenView.cfg.level + "%"; screenSaveBar(); });
  byId("screen-library").addEventListener("toggle", () => { if (byId("screen-library").open && screenView.data) renderScreenBuiltin(); });
  byId("screen-tools").addEventListener("click", event => {
    const button = event.target.closest("button");
    if (!button) return;
    if (button.dataset.tool) screenView.tool = button.dataset.tool;
    if (screenView.tool !== "clock") screenView.clockPop = false;
    if (button.dataset.level) { screenView.level = Number(button.dataset.level); screenView.tool = "brush"; }
    if (button.id === "screen-undo") { screenRestore(screenView.undo, screenView.redo); return; }
    if (button.id === "screen-redo") { screenRestore(screenView.redo, screenView.undo); return; }
    screenToolState(); screenCaption(); renderScreenClockPop();
  });
  for (const button of byId("screen-tools").querySelectorAll("[data-level]")) { const v = Number(button.dataset.level); button.style.background = `rgb(${v},${v},${Math.round(v * .96)})`; }
  const canvas = byId("screen-canvas");
  canvas.addEventListener("pointerdown", screenPointerDown);
  canvas.addEventListener("pointermove", screenPointerMove);
  canvas.addEventListener("pointerup", screenPointerUp);
  canvas.addEventListener("pointercancel", screenPointerUp);
  canvas.addEventListener("pointerleave", () => { screenView.hover = null; });
  canvas.addEventListener("contextmenu", event => { if (screenEditable()) event.preventDefault(); });
  const ops = { "screen-frame-add": "add", "screen-frame-copy": "copy", "screen-frame-delete": "delete", "screen-frame-left": "left", "screen-frame-right": "right", "screen-frame-clear": "clear" };
  for (const [id, op] of Object.entries(ops)) byId(id).addEventListener("click", () => screenFrameOp(op));
  byId("screen-frame-ms").addEventListener("change", () => screenSetMS(false));
  byId("screen-frame-ms-all").addEventListener("click", () => screenSetMS(true));
  byId("screen-play").addEventListener("click", screenPlay);
  byId("screen-make").addEventListener("click", screenMakeFromStage);
  byId("screen-back").addEventListener("click", () => { screenView.view = "edit"; renderScreen(); });
  byId("screen-file-image").addEventListener("change", event => { const file = event.target.files[0]; event.target.value = ""; if (file) screenImportImage(file); });
  byId("screen-file-json").addEventListener("change", event => { const file = event.target.files[0]; event.target.value = ""; if (file) screenImportFile(file); });
  document.addEventListener("pointerdown", event => {
    if (!screenView.clockPop || event.target.closest("#screen-clock-pop") || event.target === byId("screen-canvas")) return;
    screenView.clockPop = false; renderScreenClockPop();
  });
  document.addEventListener("keydown", event => {
    if (state.page === "screen" && event.key === "Escape" && screenView.clockPop) { screenView.clockPop = false; renderScreenClockPop(); return; }
    if (state.page !== "screen" || !(event.metaKey || event.ctrlKey) || event.key.toLowerCase() !== "z" || event.target.closest("input,textarea,select")) return;
    if (!screenEditable()) return;
    event.preventDefault();
    if (event.shiftKey) screenRestore(screenView.redo, screenView.undo); else screenRestore(screenView.undo, screenView.redo);
  });
  window.addEventListener("hashchange", () => { if (state.page !== "screen") window.clearTimeout(screenView.clockTimer); });
}
