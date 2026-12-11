"use strict";

// LED ring page for the Station Max fork: an editor of ring looks. A look is
// colour (gradient stops) × shape × motion, and led-painter on the speaker does
// the same maths. The rules live in led.json next to the Bridge config;
// led-painter rereads the file by itself, so saving applies at once and never
// restarts Bridge.
const RING_SEGMENTS = 24, RING_TURN = Math.PI * 2;
const ringScenes = [
  { id: "idle", title: "Тишина", full: "Тишина", hint: "Колонка молчит и никого не слушает." },
  { id: "alice_active", title: "Алиса", full: "Алиса", hint: "Алиса услышала своё имя, слушает, отвечает, показывает громкость или таймер." },
  { id: "llm_thinking", title: "Думает", full: "Нейросеть думает", hint: "Фраза ушла нейросети, ответа ещё нет." },
  { id: "llm_speaking", title: "Отвечает", full: "Нейросеть отвечает", hint: "Ответ нейросети звучит." },
  { id: "llm_followup", title: "Ждёт", full: "Ждёт продолжения", hint: "После ответа колонка несколько секунд слушает без слова активации." },
  { id: "screen_clock", title: "Мои часы", full: "На экране мои часы", hint: "На экране часы или картинка из вкладки «Экран». Пока они показаны, Яндекс держит на кольце медленное дыхание." }
];
const ringEvents = [
  { id: "llm_error", title: "Нейросеть не ответила" },
  { id: "tool_call", title: "Нейросеть вызвала инструмент" },
  { id: "music_start", title: "Алиса включила музыку" },
  { id: "whisper", title: "Ответ шёпотом" },
  { id: "bridge_start", title: "Bridge запустился" }
];
const ringEffectNames = { flash: "Вспышка", sweep: "Проход по кругу", ripple: "Волна от начала" };
const ringSwatches = ["#0BDA51", "#19E68C", "#2CC8FF", "#3F6BFF", "#7A5CFF", "#FF2D92", "#FF3B30", "#FF7A1A", "#FFC83A", "#FFFFFF"];
const ringAurora = [{ at: 0, color: "#19E68C" }, { at: .34, color: "#2CC8FF" }, { at: .67, color: "#7A5CFF" }];
// Built-in looks. They carry only what differs from ringBaseLook.
const ringBuiltins = [
  { name: "Малахит", look: { colors: [{ at: 0, color: "#0BDA51" }], shape: "alice" } },
  { name: "Северное сияние", look: { colors: ringAurora, shape: "alice", rotate: { on: true, period_ms: 6000 } } },
  { name: "Комета", look: { colors: [{ at: 0, color: "#FFFFFF" }, { at: .5, color: "#2CC8FF" }], shape: "comet", size: 45, rotate: { on: true, period_ms: 1400 } } },
  { name: "Закат", look: { colors: [{ at: 0, color: "#FF5E3A" }, { at: .4, color: "#FF2D92" }, { at: .75, color: "#FFB03A" }], shape: "full", rotate: { on: true, period_ms: 9000 }, breathe: { on: true, period_ms: 4000, depth: 50 } } },
  { name: "Лава", look: { colors: [{ at: 0, color: "#FF2A00" }, { at: .5, color: "#FF9A00" }], spread: "time", cycle_ms: 4000, shape: "full", sparkle: { on: true, amount: 60 } } },
  { name: "Лёд", look: { colors: [{ at: 0, color: "#BDEBFF" }, { at: .5, color: "#3FA9FF" }], shape: "arc", count: 3, size: 16, rotate: { on: true, period_ms: 7000, dir: -1 } } },
  { name: "Радуга", look: { colors: [{ at: 0, color: "#FF3B30" }, { at: .17, color: "#FFC83A" }, { at: .34, color: "#0BDA51" }, { at: .5, color: "#2CC8FF" }, { at: .67, color: "#3F6BFF" }, { at: .84, color: "#FF2D92" }], shape: "full", rotate: { on: true, period_ms: 4000 } } }
];
const ringScript = [["idle", 1100], ["alice_active", 2200], ["llm_thinking", 2800], ["llm_speaking", 3800], ["llm_followup", 2400], ["idle", 1200], ["screen_clock", 2400]];
const ringGeo = { ring: .37, width: .044, body: .455, top: .295, handle: .455 };
const ringStill = window.matchMedia("(prefers-reduced-motion: reduce)").matches;
const ringView = {
  data: null, draft: null, rules: [], busy: false, scene: "llm_thinking", stop: 0, personaStop: new Map(),
  view: null, playing: 0, paused: ringStill, fx: null, fade: null, peek: null, frozen: 1700, redraw: true, thumbsAt: 0, raf: 0,
  live: false, liveTimer: 0, liveBusy: false, liveAgain: false, liveKeep: 0, grad: null, pop: null
};

function ringClone(value) { return JSON.parse(JSON.stringify(value)); }
// Key order differs between the server and local edits, so compare with sorted keys.
function ringText(value) {
  if (Array.isArray(value)) return "[" + value.map(ringText).join(",") + "]";
  if (value && typeof value === "object") return "{" + Object.keys(value).sort().map(key => JSON.stringify(key) + ":" + ringText(value[key])).join(",") + "}";
  return JSON.stringify(value) ?? "null";
}
function ringSame(left, right) { return ringText(left) === ringText(right); }
function ringDirty() { return Boolean(ringView.data && ringView.draft) && !ringSame(ringView.draft, ringView.data.config); }
function ringLook() { return ringView.draft.scenes[ringView.scene]; }
function ringBaseLook() { return ringClone(ringView.data.defaults.scenes.llm_speaking); }
function ringMakeLook(over) {
  const look = { ...ringBaseLook(), ...ringClone(over), owner: "mine" };
  for (const key of ["rotate", "breathe", "sparkle"]) look[key] = { ...ringBaseLook()[key], ...(over[key] || {}) };
  return look;
}
// "By default" resets what the ring shows; saved looks and the wiring of this speaker stay.
function ringDefaultDraft() {
  const draft = ringClone(ringView.data.defaults), now = ringView.draft;
  return { ...draft, presets: ringClone(now.presets), offset: now.offset, mirror: now.mirror, gamma: now.gamma };
}

/* ---------- engine: mirrors render() and fx.apply() in led-painter ---------- */
const ringFrac = x => ((x % 1) + 1) % 1;
const ringClamp = (x, low = 0, high = 1) => Math.min(high, Math.max(low, x));
const ringNumber = (value, digits = 1) => Number(value).toLocaleString("ru-RU", { maximumFractionDigits: digits });
const ringSeconds = ms => ringNumber(ms / 1000, 2) + " с";
const ringRound = x => Math.round(x * 1000) / 1000;
const ringLinear = c => Math.pow(c / 255, 2.2), ringScreen = c => Math.round(255 * Math.pow(ringClamp(c), 1 / 2.2));
function ringRGB(hex) { const v = parseInt(hex.slice(1), 16); return [v >> 16 & 255, v >> 8 & 255, v & 255]; }
function ringHex(rgb) { return "#" + rgb.map(c => Math.round(c).toString(16).padStart(2, "0")).join("").toUpperCase(); }
// The gradient is a closed loop: after the last stop the colour returns to the first.
function ringGradient(stops, position) {
  const sorted = [...stops].sort((a, b) => a.at - b.at);
  if (sorted.length === 1) return ringRGB(sorted[0].color);
  const p = ringFrac(position);
  let from = sorted[sorted.length - 1], to = sorted[0];
  for (let index = 0; index < sorted.length; index++) if (p < sorted[index].at) { to = sorted[index]; from = sorted[(index - 1 + sorted.length) % sorted.length]; break; }
  const span = ringFrac(to.at - from.at) || 1, part = ringFrac(p - from.at) / span;
  const a = ringRGB(from.color), b = ringRGB(to.color);
  return a.map((channel, index) => ringScreen(ringLinear(channel) + (ringLinear(b[index]) - ringLinear(channel)) * part));
}
function ringNoise(index, step) { const x = Math.sin(index * 127.1 + step * 311.7) * 43758.5453; return x - Math.floor(x); }
// A sketch of Alice's own animations: on the speaker Yandex draws them.
function ringAlice(scene, t) {
  const out = new Array(RING_SEGMENTS).fill(0);
  if (scene === "idle") return out;
  for (let index = 0; index < RING_SEGMENTS; index++) {
    const p = index / RING_SEGMENTS;
    if (scene === "llm_thinking") out[index] = Math.pow(.5 + .5 * Math.sin(RING_TURN * (t / 1.3 - p * 2)), 2);
    else if (scene === "screen_clock") out[index] = .15 + .85 * (.5 - .5 * Math.cos(RING_TURN * t / 1.5));
    else if (scene === "llm_speaking") out[index] = ringClamp(.25 + .75 * Math.abs(Math.sin(t * 5.3) * Math.sin(t * 1.9 + .6)) * (.75 + .25 * Math.sin(RING_TURN * p * 3 + t * 2)));
    else out[index] = .35 + .65 * (.5 + .5 * Math.sin(RING_TURN * (t / 1.6 - p)));
  }
  return out;
}
function ringLookFrame(look, scene, t) {
  const alice = ringAlice(scene, t), out = [], size = look.size / 100;
  const turn = look.rotate.on ? t * 1000 / look.rotate.period_ms * look.rotate.dir : 0, moving = look.shape === "comet" || look.shape === "arc";
  for (let index = 0; index < RING_SEGMENTS; index++) {
    const p = index / RING_SEGMENTS;
    if (look.owner === "off") { out.push([0, 0, 0]); continue; }
    if (look.owner === "alice") { out.push(ringGradient([{ at: 0, color: "#7A3CFF" }, { at: .5, color: "#C86BFF" }], p - t / 5).map(c => c * alice[index])); continue; }
    const color = look.spread === "time" ? ringGradient(look.colors, t * 1000 / look.cycle_ms) : ringGradient(look.colors, moving ? p : p - turn);
    let level = 1;
    if (look.shape === "alice") level = alice[index];
    else if (moving) {
      level = 0;
      for (let k = 0; k < look.count; k++) {
        const head = turn + k / look.count;
        if (look.shape === "comet") { const behind = look.rotate.dir < 0 ? ringFrac(p - head) : ringFrac(head - p); if (behind < size) level = Math.max(level, Math.pow(1 - behind / size, 2)); }
        else { const away = Math.abs(ringFrac(p - head + .5) - .5); level = Math.max(level, ringClamp((size / 2 - away) * RING_SEGMENTS + .5)); }
      }
    }
    if (look.breathe.on) level *= 1 - look.breathe.depth / 100 * (.5 + .5 * Math.cos(RING_TURN * t * 1000 / look.breathe.period_ms));
    if (look.sparkle.on) level *= 1 - look.sparkle.amount / 100 * ringNoise(index, Math.floor(t * 12));
    level *= look.level / 100;
    out.push(color.map(c => c * level));
  }
  return out;
}
function ringEffectLevels(fx, elapsed) {
  const out = new Array(RING_SEGMENTS).fill(0);
  if (fx.effect === "flash") { if (elapsed >= 700) return null; return out.fill(elapsed % 350 < 175 ? 1 : 0); }
  const front = elapsed / (fx.effect === "sweep" ? 750 : 950);
  if (front >= 1.25) return null;
  for (let index = 0; index < RING_SEGMENTS; index++) {
    const p = index / RING_SEGMENTS;
    if (fx.effect === "sweep") { const behind = front - p; out[index] = behind >= 0 && behind < .25 ? 1 - behind / .25 : 0; }
    else { const distance = Math.min(p, 1 - p) * 2; out[index] = ringClamp(1 - Math.abs(distance - front) / .28) * ringClamp(1.25 - front); }
  }
  return out;
}
function ringFrame(now) {
  const t = now / 1000, draft = ringView.draft, scene = ringView.view || ringView.scene;
  if (ringView.peek && now >= ringView.peek.until) { ringView.peek = null; ringStage(); }
  let frame = ringView.peek ? ringLookFrame(ringView.peek.look, "llm_speaking", t) : ringLookFrame(draft.scenes[scene], scene, t);
  if (ringView.fade) {
    const k = (now - ringView.fade.start) / Math.max(1, draft.fade_ms);
    if (k >= 1) ringView.fade = null;
    else { const old = ringLookFrame(draft.scenes[ringView.fade.from], ringView.fade.from, t); frame = frame.map((rgb, index) => rgb.map((c, channel) => old[index][channel] + (c - old[index][channel]) * k)); }
  }
  if (ringView.fx) {
    const levels = ringEffectLevels(ringView.fx, now - ringView.fx.start);
    if (!levels) ringView.fx = null;
    else { const color = ringRGB(ringView.fx.color).map(c => c * ringView.fx.level / 100); frame = frame.map((rgb, index) => rgb.map((c, channel) => c + (color[channel] - c) * levels[index])); }
  }
  return frame.map(rgb => rgb.map(c => c * draft.brightness / 100));
}

/* ---------- drawing ---------- */
function ringFit(canvas) {
  const ratio = Math.min(window.devicePixelRatio || 1, 2), size = canvas.clientWidth;
  if (canvas.width !== Math.round(size * ratio)) canvas.width = canvas.height = Math.round(size * ratio);
  const ctx = canvas.getContext("2d"); ctx.setTransform(ratio, 0, 0, ratio, 0, 0);
  return [ctx, size];
}
// An LED looks brighter than its number: lift the weak values.
function ringShown(rgb) {
  const peak = Math.max(...rgb, 1), boost = Math.pow(peak / 255, .6) / (peak / 255);
  return rgb.map(c => Math.round(ringClamp(c * boost / 255) * 255));
}
function ringDrawStage(frame) {
  const [ctx, size] = ringFit(byId("ring-canvas")), mid = size / 2;
  if (!size) return false;
  ctx.clearRect(0, 0, size, size);
  const body = ctx.createRadialGradient(mid, mid, size * .1, mid, mid, size * ringGeo.body);
  body.addColorStop(0, "#11181c"); body.addColorStop(.72, "#0c1215"); body.addColorStop(1, "#080c0e");
  ctx.fillStyle = body; ctx.beginPath(); ctx.arc(mid, mid, size * ringGeo.body, 0, RING_TURN); ctx.fill();
  ctx.strokeStyle = "rgba(255,255,255,.07)"; ctx.lineWidth = 1; ctx.stroke();
  const radius = size * ringGeo.ring, step = RING_TURN / RING_SEGMENTS, gap = step * .2;
  ctx.lineCap = "round"; ctx.lineWidth = size * ringGeo.width;
  // Glow on the body: a wide blurred pass under the segments.
  ctx.save(); ctx.globalCompositeOperation = "lighter";
  frame.forEach((rgb, index) => {
    const [r, g, b] = ringShown(rgb), power = Math.max(r, g, b) / 255;
    if (power < .02) return;
    const a = -Math.PI / 2 + index * step;
    ctx.shadowColor = "rgba(" + r + "," + g + "," + b + "," + (.9 * power).toFixed(3) + ")"; ctx.shadowBlur = size * .13;
    ctx.strokeStyle = "rgba(" + r + "," + g + "," + b + ",.3)";
    ctx.beginPath(); ctx.arc(mid, mid, radius, a - step / 2 + gap / 2, a + step / 2 - gap / 2); ctx.stroke();
  });
  ctx.restore();
  frame.forEach((rgb, index) => {
    const [r, g, b] = ringShown(rgb), a = -Math.PI / 2 + index * step;
    ctx.strokeStyle = "rgba(255,255,255,.05)";
    ctx.beginPath(); ctx.arc(mid, mid, radius, a - step / 2 + gap / 2, a + step / 2 - gap / 2); ctx.stroke();
    if (Math.max(r, g, b) < 4) return;
    ctx.strokeStyle = "rgb(" + r + "," + g + "," + b + ")";
    ctx.shadowColor = "rgb(" + r + "," + g + "," + b + ")"; ctx.shadowBlur = size * .028 * Math.max(r, g, b) / 255;
    ctx.beginPath(); ctx.arc(mid, mid, radius, a - step / 2 + gap / 2, a + step / 2 - gap / 2); ctx.stroke();
    ctx.shadowBlur = 0;
  });
  const top = ctx.createRadialGradient(mid, mid - size * .05, 0, mid, mid, size * ringGeo.top);
  top.addColorStop(0, "#0d1316"); top.addColorStop(1, "#070a0c");
  ctx.fillStyle = top; ctx.beginPath(); ctx.arc(mid, mid, size * ringGeo.top, 0, RING_TURN); ctx.fill();
  ctx.strokeStyle = "rgba(255,255,255,.06)"; ctx.lineWidth = 1; ctx.stroke();
  return true;
}
function ringDrawThumb(canvas, frame) {
  const [ctx, size] = ringFit(canvas), mid = size / 2, step = RING_TURN / RING_SEGMENTS;
  if (!size) return;
  ctx.clearRect(0, 0, size, size); ctx.lineCap = "butt"; ctx.lineWidth = size * .13;
  frame.forEach((rgb, index) => {
    const [r, g, b] = ringShown(rgb), a = -Math.PI / 2 + index * step;
    ctx.strokeStyle = Math.max(r, g, b) < 6 ? "rgba(255,255,255,.1)" : "rgb(" + r + "," + g + "," + b + ")";
    ctx.beginPath(); ctx.arc(mid, mid, size * .36, a - step * .36, a + step * .36); ctx.stroke();
  });
}
function ringTick(now) {
  if (state.page !== "ring" || !ringView.draft) { ringView.raf = 0; ringLeave(); return; }
  const still = ringView.paused && !ringView.fx && !ringView.fade && !ringView.peek, repaint = ringView.redraw;
  if (!still || repaint) {
    if (!still) ringView.frozen = now;
    if (ringDrawStage(ringFrame(ringView.frozen))) ringView.redraw = false;
  }
  if (repaint || !ringView.thumbsAt || (!ringStill && now - ringView.thumbsAt > 90)) {
    ringView.thumbsAt = now;
    const t = ringView.frozen / 1000, master = ringView.draft.brightness / 100;
    for (const scene of ringScenes) ringDrawThumb(byId("ring-thumb-" + scene.id), ringLookFrame(ringView.draft.scenes[scene.id], scene.id, t).map(rgb => rgb.map(c => c * master)));
  }
  ringView.raf = requestAnimationFrame(ringTick);
}

/* ---------- small builders ---------- */
function ringButton(className, text) { const node = element("button", className, text); node.type = "button"; return node; }
function ringSegment(key, label, value, options, pick) {
  const group = element("div", "ring-seg" + (options.length === 4 ? " grid2" : ""));
  group.setAttribute("role", "group"); group.setAttribute("aria-label", label);
  for (const [option, text, blocked] of options) {
    const node = ringButton("", text);
    node.dataset.key = key + ":" + option; node.setAttribute("aria-pressed", String(value === option));
    if (blocked) { node.disabled = true; node.title = blocked; }
    node.addEventListener("click", () => pick(option));
    group.append(node);
  }
  return group;
}
function ringRange(key, label, value, min, max, step, format, input) {
  const row = element("label", "ring-row"), slider = element("input"), output = element("output", "", format(value));
  slider.type = "range"; slider.min = min; slider.max = max; slider.step = step; slider.value = value; slider.dataset.key = key;
  slider.addEventListener("input", () => { const next = Number(slider.value); output.textContent = format(next); input(next); });
  row.append(element("span", "", label), slider, output);
  return row;
}
function ringSwitch(key, label, checked, change) {
  const row = element("label", "ring-switch"), box = element("input");
  box.type = "checkbox"; box.checked = checked; box.dataset.key = key;
  box.addEventListener("change", () => change(box.checked));
  row.append(box, element("span", "", label));
  return row;
}
function ringSub(...children) { const node = element("div", "ring-sub"); node.append(...children); return node; }
function ringPart(title, blocked, ...children) {
  const part = element("div", "ring-part");
  part.append(element("h4", "", title), ...children.filter(Boolean));
  if (blocked) { part.inert = true; part.classList.add("blocked"); }
  return part;
}
function ringGradientCSS(stops, kind) {
  const marks = [];
  for (let index = 0; index <= 24; index++) marks.push(ringHex(ringGradient(stops, index / 24)) + " " + (index / 24 * 100).toFixed(1) + "%");
  return (kind === "conic" ? "conic-gradient(" : "linear-gradient(90deg,") + marks.join(",") + ")";
}

/* ---------- gradient stops: a draggable button on the bar or around the ring ---------- */
// hooks: selected() → index, select(index), moved() after a drag or recolour, rebuilt() after add or remove.
function ringStopButton(stops, index, className, measure, hooks) {
  const node = ringButton(className);
  node.dataset.key = className + ":" + index;
  node.setAttribute("aria-label", "Цвет " + (index + 1) + " из " + stops.length + ". Стрелки двигают, Enter открывает цвет, Delete удаляет.");
  node.addEventListener("pointerdown", event => {
    event.preventDefault(); event.stopPropagation(); node.focus(); node.setPointerCapture(event.pointerId);
    hooks.select(index);
    const x0 = event.clientX, y0 = event.clientY;
    let dragged = false;
    const move = moveEvent => {
      if (!dragged && Math.hypot(moveEvent.clientX - x0, moveEvent.clientY - y0) < 4) return;
      if (!dragged) { dragged = true; hooks.dragStart?.(); }
      stops[index].at = measure(moveEvent); hooks.moved();
    };
    const up = upEvent => {
      node.removeEventListener("pointermove", move); node.removeEventListener("pointerup", up); node.removeEventListener("pointercancel", up);
      if (!dragged && upEvent.type === "pointerup") hooks.tap?.(index);
    };
    node.addEventListener("pointermove", move); node.addEventListener("pointerup", up); node.addEventListener("pointercancel", up);
  });
  // On the ring a double click opens the colour; on the bar it removes the stop, as before.
  node.addEventListener("dblclick", () => { if (hooks.double) hooks.double(index); else ringRemoveStop(stops, index, hooks); });
  node.addEventListener("keydown", event => {
    if (event.key === "ArrowLeft" || event.key === "ArrowRight") { event.preventDefault(); stops[index].at = ringRound(ringFrac(stops[index].at + (event.key === "ArrowRight" ? 1 : -1) / 48)); hooks.moved(); }
    if (event.key === "Delete" || event.key === "Backspace") { event.preventDefault(); ringRemoveStop(stops, index, hooks); }
    if (event.key === "Enter" && hooks.double) { event.preventDefault(); hooks.double(index); }
  });
  node.addEventListener("focus", () => hooks.select(index));
  return node;
}
function ringAddStop(stops, at, hooks) {
  if (stops.length >= 8) { message("ring-message", "В градиенте помещается не больше восьми цветов."); return; }
  stops.push({ at: ringRound(ringFrac(at)), color: ringHex(ringGradient(stops, at)) });
  hooks.select(stops.length - 1); hooks.rebuilt();
}
function ringRemoveStop(stops, index, hooks) {
  if (stops.length < 2) return;
  stops.splice(index, 1);
  hooks.select(Math.max(0, Math.min(hooks.selected(), stops.length - 1))); hooks.rebuilt();
}
// The bar editor: gradient strip with stops, colour of the selected stop, quick colours.
function ringStopsEditor(stops, hooks, swatches) {
  const wrap = element("div", "ring-grad"), bar = element("div", "ring-gradbar");
  bar.title = "Щелчок добавляет цвет";
  const position = event => { const box = bar.getBoundingClientRect(); return ringRound(ringClamp((event.clientX - box.left) / box.width, 0, .999)); };
  const buttons = stops.map((_, index) => ringStopButton(stops, index, "ring-stop", position, hooks));
  bar.append(...buttons);
  bar.addEventListener("pointerdown", event => { if (event.target === bar) ringAddStop(stops, position(event), hooks); });
  const edit = element("div", "ring-stop-edit"), picker = element("input"), code = element("code"), remove = ringButton("", "Убрать цвет");
  picker.type = "color"; picker.setAttribute("aria-label", "Цвет выбранной точки"); picker.dataset.key = "stop-color";
  picker.addEventListener("input", () => { stops[hooks.selected()].color = picker.value.toUpperCase(); hooks.moved(); });
  remove.disabled = stops.length < 2; remove.dataset.key = "stop-remove";
  remove.addEventListener("click", () => ringRemoveStop(stops, hooks.selected(), hooks));
  edit.append(picker, code, remove);
  wrap.append(bar, edit);
  if (swatches) {
    const row = element("div", "ring-swatches"); row.setAttribute("role", "group"); row.setAttribute("aria-label", "Быстрые цвета");
    for (const color of ringSwatches) {
      const node = ringButton(); node.style.background = color; node.setAttribute("aria-label", "Цвет " + color); node.dataset.key = "swatch:" + color;
      node.addEventListener("click", () => { stops[hooks.selected()].color = color; hooks.moved(); });
      row.append(node);
    }
    wrap.append(row);
  }
  wrap.place = () => {
    const selected = hooks.selected();
    bar.style.background = ringGradientCSS(stops);
    buttons.forEach((node, index) => { node.style.left = stops[index].at * 100 + "%"; node.style.background = stops[index].color; node.setAttribute("aria-pressed", String(index === selected)); });
    picker.value = stops[selected].color.toLowerCase(); code.textContent = stops[selected].color;
  };
  wrap.place();
  return wrap;
}
const ringSceneHooks = {
  selected: () => Math.min(ringView.stop, ringLook().colors.length - 1),
  select: index => { if (ringView.stop !== index) { ringView.stop = index; if (ringView.pop && ringView.pop.index !== index) ringView.pop = null; renderRingPop(); ringPlaceStops(); } },
  moved: () => { ringPlaceStops(); ringChanged(); },
  rebuilt: () => { renderRingEditor(); ringChanged(); },
  dragStart: () => ringClosePop(),
  // Points on the ring: a click shows a small menu, a double click the colour itself.
  tap: index => { ringView.pop = { index, full: Boolean(ringView.pop?.full && ringView.pop.index === index) }; renderRingPop(); },
  double: index => { ringView.pop = { index, full: true }; renderRingPop(); byId("ring-pop").querySelector("input[type=text]")?.select(); }
};

/* ---------- popover next to a point on the ring ---------- */
function ringClosePop() { if (!ringView.pop) return; ringView.pop = null; renderRingPop(); }
function renderRingPop() {
  const host = byId("ring-pop"), look = ringLook(), pop = ringView.pop;
  const stop = pop && ringOnRing() ? look.colors[pop.index] : null;
  host.hidden = !stop;
  if (!stop) { ringView.pop = null; host.replaceChildren(); return; }
  const stops = look.colors, index = pop.index, hooks = ringSceneHooks;
  const recolor = color => { stops[index].color = color; hooks.moved(); syncPop(); };
  const remove = ringButton("ring-pop-remove", "Удалить");
  remove.disabled = stops.length < 2; remove.title = stops.length < 2 ? "Последний цвет удалить нельзя" : "Убрать этот цвет";
  remove.addEventListener("click", () => { ringView.pop = null; ringRemoveStop(stops, index, hooks); });
  const chip = ringButton("ring-pop-chip"); chip.setAttribute("aria-label", "Изменить цвет"); chip.title = "Изменить цвет (двойной щелчок по точке)";
  chip.addEventListener("click", () => hooks.double(index));
  let syncPop;
  if (!pop.full) {
    const code = element("code", "ring-pop-code");
    host.replaceChildren(chip, code, remove);
    host.dataset.full = "";
    syncPop = () => { chip.style.background = stops[index].color; code.textContent = stops[index].color; };
  } else {
    const head = element("div", "ring-pop-head"), close = ringButton("ring-pop-close", "×");
    close.setAttribute("aria-label", "Закрыть"); close.addEventListener("click", ringClosePop);
    head.append(element("strong", "", "Цвет " + (index + 1) + " из " + stops.length), close);
    const row = element("div", "ring-pop-row"), picker = element("input"), hex = element("input");
    picker.type = "color"; picker.setAttribute("aria-label", "Выбрать цвет");
    picker.addEventListener("input", () => recolor(picker.value.toUpperCase()));
    hex.type = "text"; hex.maxLength = 7; hex.spellcheck = false; hex.autocomplete = "off"; hex.setAttribute("aria-label", "HEX");
    const apply = () => {
      const value = hex.value.trim().replace(/^#?/, "#").toUpperCase();
      const ok = /^#[0-9A-F]{6}$/.test(value) || /^#[0-9A-F]{3}$/.test(value);
      hex.classList.toggle("bad", !ok);
      if (ok) recolor(value.length === 4 ? "#" + [...value.slice(1)].map(c => c + c).join("") : value);
    };
    hex.addEventListener("input", () => { if (/^#?[0-9a-f]{6}$/i.test(hex.value.trim())) apply(); else hex.classList.remove("bad"); });
    hex.addEventListener("change", apply);
    hex.addEventListener("keydown", event => { if (event.key === "Enter") { event.preventDefault(); apply(); if (!hex.classList.contains("bad")) ringClosePop(); } });
    row.append(picker, element("span", "ring-pop-label", "HEX"), hex);
    const swatches = element("div", "ring-pop-swatches"); swatches.setAttribute("role", "group"); swatches.setAttribute("aria-label", "Быстрые цвета");
    for (const color of ringSwatches) {
      const node = ringButton(); node.style.background = color; node.setAttribute("aria-label", "Цвет " + color);
      node.addEventListener("click", () => recolor(color));
      swatches.append(node);
    }
    const foot = element("div", "ring-pop-foot"); foot.append(remove);
    host.replaceChildren(head, row, swatches, foot);
    host.dataset.full = "1";
    syncPop = () => {
      picker.value = stops[index].color.toLowerCase();
      if (document.activeElement !== hex) { hex.value = stops[index].color; hex.classList.remove("bad"); }
      for (const node of swatches.children) node.setAttribute("aria-pressed", String(node.getAttribute("aria-label") === "Цвет " + stops[index].color));
    };
  }
  syncPop();
  ringPlacePop();
}
// Keeps the popover beside its point: outside the ring, on the side with room.
function ringPlacePop() {
  const host = byId("ring-pop"), pop = ringView.pop;
  if (host.hidden || !pop) return;
  const handle = byId("ring-handles").children[pop.index], side = host.parentElement;
  if (!handle) return;
  const h = handle.getBoundingClientRect(), box = side.getBoundingClientRect();
  const cx = h.left + h.width / 2 - box.left, cy = h.top + h.height / 2 - box.top;
  const width = host.offsetWidth, height = host.offsetHeight, gap = 18;
  const below = cy + gap + height < box.height - 8 || cy - gap - height < 8;
  const x = Math.max(8, Math.min(box.width - width - 8, cx - width / 2));
  const y = below ? cy + gap : cy - gap - height;
  host.style.left = x + "px"; host.style.top = y + "px";
  host.dataset.place = below ? "below" : "above";
  host.style.setProperty("--arrow", Math.max(14, Math.min(width - 14, cx - x)) + "px");
}
function ringAngle(event) {
  const box = byId("ring-stage").getBoundingClientRect();
  return ringRound(ringFrac(Math.round(ringFrac(Math.atan2(event.clientY - box.top - box.height / 2, event.clientX - box.left - box.width / 2) / RING_TURN + .25) * 48) / 48));
}
function ringOnRing() { const look = ringLook(); return look.owner === "mine" && look.spread === "ring" && !ringView.view && !ringView.peek; }
function ringPlaceStops() {
  const look = ringLook(), handles = byId("ring-handles");
  handles.hidden = !ringOnRing();
  [...handles.children].forEach((node, index) => {
    const stop = look.colors[index]; if (!stop) return;
    const angle = stop.at * RING_TURN - Math.PI / 2;
    node.style.left = (50 + Math.cos(angle) * ringGeo.handle * 100) + "%"; node.style.top = (50 + Math.sin(angle) * ringGeo.handle * 100) + "%";
    node.style.background = stop.color; node.setAttribute("aria-pressed", String(index === ringView.stop));
  });
  if (ringView.grad) ringView.grad.place();
  if (ringView.pop) ringPlacePop();
  ringView.redraw = true;
}

/* ---------- conversation strip and the stage ---------- */
function ringLookSummary(look, scene) {
  if (look.owner === "alice") return scene === "idle" ? "Рисует Яндекс: кольцо тёмное." : "Рисует Яндекс, как обычно.";
  if (look.owner === "off") return "Кольцо погашено.";
  const parts = [{ full: "Всё кольцо", comet: look.count > 1 ? "Огоньки: " + look.count : "Огонёк", arc: look.count > 1 ? "Дуги: " + look.count : "Дуга", alice: "Анимация Алисы" }[look.shape]];
  parts.push(look.colors.length === 1 ? "один цвет" : look.spread === "time" ? "цвета сменяются за " + ringSeconds(look.cycle_ms) : "градиент, цветов: " + look.colors.length);
  if (look.rotate.on) parts.push("оборот за " + ringSeconds(look.rotate.period_ms));
  if (look.breathe.on) parts.push("дыхание");
  if (look.sparkle.on) parts.push("мерцание");
  return parts.join(", ") + ".";
}
function ringCanShow() { const painter = ringView.data?.painter || {}; return Boolean(painter.running) && Number(String(painter.version || "").replace(/^v/, "")) >= 6; }
function ringStage() {
  const host = byId("ring-scenes");
  if (!host.children.length) for (const scene of ringScenes) {
    const node = ringButton("ring-scene"), canvas = element("canvas");
    node.dataset.scene = scene.id; node.title = scene.hint; canvas.id = "ring-thumb-" + scene.id;
    node.append(canvas, element("span", "", scene.title));
    node.addEventListener("click", () => ringSelectScene(scene.id));
    host.append(node);
  }
  for (const node of host.children) {
    node.setAttribute("aria-pressed", String(node.dataset.scene === ringView.scene));
    node.classList.toggle("now", ringView.view === node.dataset.scene);
  }
  const scene = ringScenes.find(item => item.id === (ringView.view || ringView.scene));
  byId("ring-scene-title").textContent = ringView.peek ? ringView.peek.title : scene.full;
  byId("ring-scene-summary").textContent = ringView.peek ? "Так ход нейросети выглядит для этого правила." : ringLookSummary(ringView.draft.scenes[scene.id], scene.id);
  const look = ringLook();
  byId("ring-hint").textContent = ringView.view || ringView.peek ? "" : ringOnRing() ? "Тяните точки · щелчок по кольцу — новый цвет · по точке — удалить · двойной — HEX"
    : look.owner === "alice" ? "Этот момент рисует Яндекс. Выберите «Свой вид», чтобы настроить его."
    : look.owner === "off" ? "В этот момент кольцо погашено: анимация Алисы не видна."
    : "Цвета сменяются во времени: их порядок задаётся на полосе справа.";
  byId("ring-play").textContent = ringView.playing ? "Остановить" : "Проиграть разговор";
  byId("ring-pause").textContent = ringView.paused ? "Продолжить" : "Пауза";
  const live = byId("ring-live"), can = ringCanShow();
  live.disabled = !can; live.checked = ringView.live && can;
  byId("ring-live-note").hidden = can;
  live.closest("label").title = can ? "Кольцо на колонке повторяет то, что вы настраиваете здесь" : "Показ на колонке работает с led-painter v6";
  byId("ring-handles").hidden = !ringOnRing();
  if (!ringOnRing() && ringView.pop) ringClosePop();
  ringView.redraw = true;
}
function ringCrossfade(from) { if (ringView.draft.fade_ms > 0) ringView.fade = { from, start: performance.now() }; }
function ringSelectScene(id) {
  ringStopPlay(); ringView.peek = null;
  if (id !== ringView.scene) ringCrossfade(ringView.scene);
  ringView.scene = id; ringView.stop = 0;
  renderRingEditor(); renderRingPresets(); ringLiveSoon();
}
function ringStopPlay() {
  window.clearTimeout(ringView.playing); ringView.playing = 0;
  if (ringView.view) { ringCrossfade(ringView.view); ringView.view = null; }
}
function ringPlay() {
  if (ringView.playing) { ringStopPlay(); ringStage(); return; }
  ringView.paused = false; ringView.peek = null;
  let step = 0;
  const next = () => {
    if (step >= ringScript.length) { ringStopPlay(); ringStage(); return; }
    const [scene, ms] = ringScript[step++];
    ringCrossfade(ringView.view || ringView.scene); ringView.view = scene;
    if (scene === "llm_thinking") window.setTimeout(() => { if (ringView.playing && ringView.draft.events.tool_call.on) ringFire(ringView.draft.events.tool_call, false); }, 1300);
    ringView.playing = window.setTimeout(next, ms);
    ringStage();
  };
  next();
}

/* ---------- inspector ---------- */
function renderRingInspector() {
  const host = byId("ring-inspector"), look = ringLook(), mine = look.owner === "mine", idle = ringView.scene === "idle";
  const focused = host.contains(document.activeElement) ? document.activeElement.dataset.key : "";
  const moving = look.shape === "comet" || look.shape === "arc", rebuild = () => { renderRingEditor(); renderRingPresets(); ringChanged(); }, touch = () => { ringStage(); ringChanged(); };
  const note = text => element("p", "ring-note", text);
  const owners = [["alice", "Яндекс, как обычно"], ["mine", "Свой вид"]];
  if (!idle) owners.push(["off", "Погасить"]);
  const parts = [ringPart("Кто рисует", false,
    ringSegment("owner", "Кто рисует", look.owner, owners, value => { look.owner = value; if (idle && look.shape === "alice") look.shape = "full"; rebuild(); }),
    mine ? null : note(look.owner === "off" ? "Кольцо в этот момент тёмное, анимация Алисы спрятана." : "Кольцо остаётся у Алисы. Выберите «Свой вид» или готовый вид под кольцом."))];
  // On the ring the colours are its points; the bar is only for colours that change in time.
  ringView.grad = look.spread === "time" ? ringStopsEditor(look.colors, ringSceneHooks, true) : null;
  parts.push(ringPart("Цвет", !mine,
    ringSegment("spread", "Как распределить цвета", look.spread, [["ring", "По кругу"], ["time", "Во времени"]], value => { look.spread = value; rebuild(); }),
    ringView.grad,
    look.spread === "time" ? ringRange("cycle", "Полный цикл", look.cycle_ms / 1000, 1, 30, .5, value => ringNumber(value) + " с", value => { look.cycle_ms = Math.round(value * 1000); touch(); }) : null,
    look.spread === "ring" ? note(look.colors.length === 1 ? "Один цвет. Щёлкните по кольцу, чтобы добавить второй и получить градиент." : "Цвета — точки на кольце: тяните, щёлкайте, двойной щелчок — HEX.") : null,
    ringView.scene.startsWith("llm_") && Object.keys(ringView.draft.personas).length ? note("Для некоторых правил заданы свои цвета — вкладка «Правила».") : null));
  parts.push(ringPart("Форма", !mine,
    ringSegment("shape", "Форма", look.shape, [["full", "Кольцо"], ["comet", "Огоньки"], ["arc", "Дуги"], ["alice", "Как Алиса", idle ? "В тишине Алиса ничего не рисует" : ""]], value => {
      look.shape = value;
      if ((value === "comet" || value === "arc") && !look.rotate.on) look.rotate.on = true;
      rebuild();
    }),
    moving ? ringRange("count", "Сколько", look.count, 1, 6, 1, String, value => { look.count = value; touch(); }) : null,
    moving ? ringRange("size", look.shape === "comet" ? "Длина хвоста" : "Длина дуги", look.size, 5, look.shape === "comet" ? 100 : 50, 1, value => value + "%", value => { look.size = value; touch(); }) : null,
    look.shape === "alice" ? note("Яркость сегментов — из анимации Алисы, цвет — ваш.") : null));
  const motions = element("div", "ring-seg ring-toggles"); motions.setAttribute("role", "group"); motions.setAttribute("aria-label", "Движение");
  for (const [key, text] of [["rotate", "Вращение"], ["breathe", "Дыхание"], ["sparkle", "Мерцание"]]) {
    const node = ringButton("", text); node.dataset.key = "motion:" + key; node.setAttribute("aria-pressed", String(look[key].on));
    node.addEventListener("click", () => { look[key].on = !look[key].on; rebuild(); });
    motions.append(node);
  }
  parts.push(ringPart("Движение", !mine, motions,
    look.rotate.on ? ringRange("rotate-period", "Оборот", look.rotate.period_ms / 1000, .4, 12, .1, value => ringNumber(value) + " с", value => { look.rotate.period_ms = Math.round(value * 1000); touch(); }) : null,
    look.rotate.on ? ringSegment("rotate-dir", "Направление", look.rotate.dir, [[1, "По часовой"], [-1, "Против часовой"]], value => { look.rotate.dir = value; rebuild(); }) : null,
    look.breathe.on ? ringRange("breathe-period", "Вдох и выдох", look.breathe.period_ms / 1000, .8, 10, .1, value => ringNumber(value) + " с", value => { look.breathe.period_ms = Math.round(value * 1000); touch(); }) : null,
    look.breathe.on ? ringRange("breathe-depth", "Глубина", look.breathe.depth, 10, 100, 1, value => value + "%", value => { look.breathe.depth = value; touch(); }) : null,
    look.sparkle.on ? ringRange("sparkle-amount", "Мерцание", look.sparkle.amount, 10, 100, 1, value => value + "%", value => { look.sparkle.amount = value; touch(); }) : null,
    look.rotate.on && !moving && (look.spread === "time" || look.colors.length === 1) ? note("Вращение не видно: цвет один на всё кольцо. Добавьте второй цвет или возьмите «Огоньки».") : null,
    ringRange("level", "Яркость вида", look.level, 1, 100, 1, value => value + "%", value => { look.level = value; touch(); })));
  host.replaceChildren(...parts);
  if (focused) host.querySelector('[data-key="' + focused + '"]')?.focus();
}
// Rebuilds everything that depends on the selected scene's look.
function renderRingEditor() {
  const look = ringLook();
  ringView.stop = Math.min(ringView.stop, look.colors.length - 1);
  renderRingInspector();
  byId("ring-handles").replaceChildren(...look.colors.map((_, index) => ringStopButton(look.colors, index, "ring-handle", ringAngle, ringSceneHooks)));
  ringPlaceStops(); ringStage(); renderRingPop();
}
// Call after any edit of the draft.
function ringChanged() {
  if (!ringView.peek) byId("ring-scene-summary").textContent = ringLookSummary(ringView.draft.scenes[ringView.view || ringView.scene], ringView.view || ringView.scene);
  ringView.redraw = true;
  ringSaveBar(); ringLiveSoon();
}

/* ---------- saved looks, events, per-rule colours ---------- */
function ringApplyLook(source) {
  const look = ringMakeLook(source);
  if (ringView.scene === "idle" && look.shape === "alice") look.shape = "full";
  ringView.draft.scenes[ringView.scene] = look; ringView.stop = 0; ringView.peek = null;
  renderRingEditor(); renderRingPresets(); ringChanged();
}
function renderRingPresets() {
  const pill = (preset, own) => {
    const node = ringButton("ring-preset"), dot = element("i");
    dot.style.background = ringGradientCSS(preset.look.colors, "conic");
    node.append(dot, element("span", "", preset.name));
    node.title = "Применить к моменту «" + (ringScenes.find(item => item.id === ringView.scene)?.title || "") + "»";
    node.addEventListener("click", () => ringApplyLook(preset.look));
    if (!own) return node;
    const group = element("span", "ring-preset-own"), remove = ringButton("ring-preset-remove", "×");
    remove.setAttribute("aria-label", "Удалить вид «" + preset.name + "»"); remove.title = "Удалить этот вид";
    remove.addEventListener("click", () => { ringView.draft.presets.splice(ringView.draft.presets.indexOf(preset), 1); renderRingPresets(); ringSaveBar(); });
    group.append(node, remove);
    return group;
  };
  const add = ringButton("ring-preset add", "+ Сохранить вид");
  add.disabled = ringLook().owner !== "mine" || ringView.draft.presets.length >= 24;
  add.addEventListener("click", () => { byId("ring-preset-form").hidden = false; byId("ring-preset-name").value = "Мой вид " + (ringView.draft.presets.length + 1); byId("ring-preset-name").select(); });
  byId("ring-presets").replaceChildren(...ringBuiltins.map(preset => pill(preset, false)), ...ringView.draft.presets.map(preset => pill(preset, true)), add);
}
function ringAddPreset() {
  const name = byId("ring-preset-name").value.trim();
  if (!name) { byId("ring-preset-name").focus(); return; }
  ringView.draft.presets.push({ name, look: ringClone(ringLook()) });
  byId("ring-preset-form").hidden = true;
  renderRingPresets(); ringSaveBar();
}
function ringFire(event, onSpeaker = true) {
  ringView.fx = { effect: event.effect, color: event.color, level: event.level, start: performance.now() };
  if (onSpeaker && ringView.live) ringSend({ event: { ...event, on: true }, ...ringWiring() });
}
function renderRingEvents() {
  byId("ring-events").replaceChildren(...ringEvents.map(item => {
    const event = ringView.draft.events[item.id], row = element("div", "ring-event" + (event.on ? "" : " off"));
    const label = element("label"), box = element("input"); box.type = "checkbox"; box.checked = event.on;
    box.addEventListener("change", () => { event.on = box.checked; row.classList.toggle("off", !event.on); ringSaveBar(); if (event.on) ringFire(event); });
    label.append(box, element("span", "", item.title));
    const effect = element("select"); effect.setAttribute("aria-label", item.title + ": эффект");
    for (const [value, text] of Object.entries(ringEffectNames)) effect.append(new Option(text, value));
    effect.value = event.effect;
    effect.addEventListener("change", () => { event.effect = effect.value; ringFire(event); ringSaveBar(); });
    const color = element("input"); color.type = "color"; color.value = event.color.toLowerCase(); color.setAttribute("aria-label", item.title + ": цвет");
    color.addEventListener("input", () => { event.color = color.value.toUpperCase(); ringSaveBar(); });
    color.addEventListener("change", () => ringFire(event));
    const show = ringButton("", "Показать"); show.addEventListener("click", () => ringFire(event));
    row.append(label, effect, color, show);
    return row;
  }));
}
function ringPersonaRow(rule) {
  const personas = ringView.draft.personas, own = Object.hasOwn(personas, rule), row = element("div", "ring-persona");
  const title = typeof ruleLabel === "function" ? ruleLabel(rule) : rule;
  const label = element("label"), box = element("input"); box.type = "checkbox"; box.checked = own;
  box.setAttribute("aria-label", title + ": свои цвета");
  box.addEventListener("change", () => {
    if (box.checked) personas[rule] = { colors: ringClone(ringView.draft.scenes.llm_speaking.colors) };
    else delete personas[rule];
    renderRingPersonas(); renderRingInspector(); ringSaveBar();
  });
  const name = element("span"); name.append(element("strong", "", title));
  if (title !== rule) name.append(element("code", "", rule));
  label.append(box, name);
  row.append(label);
  if (!own) { row.append(element("span", "muted small", "Цвета как у хода нейросети")); return row; }
  const stops = personas[rule].colors, look = () => ({ ...ringView.draft.scenes.llm_speaking, owner: "mine", colors: stops });
  const hooks = {
    selected: () => Math.min(ringView.personaStop.get(rule) || 0, stops.length - 1),
    select: index => { if (hooks.selected() !== index) { ringView.personaStop.set(rule, index); editor.place(); } },
    moved: () => { editor.place(); ringView.redraw = true; ringSaveBar(); },
    rebuilt: () => { renderRingPersonas(); ringSaveBar(); }
  };
  const editor = ringStopsEditor(stops, hooks, false), show = ringButton("", "Показать");
  show.addEventListener("click", () => {
    ringStopPlay(); ringView.peek = { look: look(), title, until: performance.now() + 6000 }; ringStage();
    if (ringView.live) ringSend({ scene: look(), seconds: 6, ...ringWiring() });
  });
  row.append(editor, show);
  return row;
}
function renderRingPersonas() {
  const rules = [...new Set([...ringView.rules, ...Object.keys(ringView.draft.personas)])];
  byId("ring-personas").replaceChildren(...rules.map(ringPersonaRow));
  if (!rules.length) byId("ring-personas").append(element("p", "muted fork-text", "Правил, которые отправляют фразы нейросети, пока нет. Они создаются на странице «Маршрутизация»."));
}

/* ---------- speaker: live preview, state, saving ---------- */
function ringWiring() { const draft = ringView.draft; return { brightness: draft.brightness, gamma: draft.gamma, offset: draft.offset, mirror: draft.mirror }; }
async function ringSend(body, quiet = false) {
  try { await post("/diagnostics/api/ring/preview", body, 5000); return true; }
  catch (error) { if (!quiet) message("ring-message", error.message, true); return false; }
}
// Shows the selected scene on the real ring. One request at a time; edits made meanwhile go in the next one.
async function ringLivePush() {
  window.clearTimeout(ringView.liveTimer); ringView.liveTimer = 0;
  if (!ringView.live || !ringView.draft) return;
  if (ringView.liveBusy) { ringView.liveAgain = true; return; }
  ringView.liveBusy = true;
  const look = ringLook();
  const sent = await ringSend(look.owner === "alice" ? { stop: true } : { scene: look, seconds: 20, ...ringWiring() });
  ringView.liveBusy = false;
  if (!sent) { ringLiveStop(false); return; }
  if (ringView.liveAgain) { ringView.liveAgain = false; ringLiveSoon(); }
}
function ringLiveSoon() { if (ringView.live && !ringView.liveTimer) ringView.liveTimer = window.setTimeout(ringLivePush, 140); }
function ringLiveStart() {
  ringView.live = true;
  ringView.liveKeep = window.setInterval(ringLivePush, 12000); // the speaker drops a preview after 20 s
  ringLivePush(); ringStage();
}
function ringLiveStop(tell = true) {
  if (!ringView.live) return;
  ringView.live = false;
  window.clearInterval(ringView.liveKeep); window.clearTimeout(ringView.liveTimer); ringView.liveTimer = 0;
  if (tell) fetch("/diagnostics/api/ring/preview", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ stop: true }), keepalive: true }).catch(() => {});
  if (ringView.draft) ringStage();
}
function ringLeave() { ringStopPlay(); ringView.peek = null; ringLiveStop(); }

function ringPainterText(painter) {
  if (!painter.installed) return ["Не установлен", false, "На колонке нет программы led-painter. Правила можно сохранить, но кольцо останется у Алисы."];
  if (painter.stopped) return ["Остановлен", false, "led-painter остановлен выключателем, кольцо у Алисы. После запуска сторож поднимет его в течение десяти секунд."];
  if (!painter.running) return ["Не запущен", false, "led-painter сейчас не работает. Сторож колонки запускает его в течение десяти секунд."];
  if (!ringCanShow()) return ["Старая версия", false, "Работает старая версия led-painter" + (painter.version ? " (" + painter.version + ")" : "") + ": эти правила она не читает. Обновите led-painter на колонке до v6."];
  const scene = ringScenes.find(item => item.id === painter.scene);
  return ["Работает", true, "led-painter " + painter.version + ". Сейчас на колонке: " + (scene ? scene.full.toLowerCase() : painter.scene || "неизвестно") + ". Сохранённые правила действуют сразу, Bridge перезапускать не нужно."];
}
function ringSaveBar() {
  const dirty = ringDirty();
  byId("ring-dirty").textContent = dirty ? "Есть несохранённые изменения" : "Нет несохранённых изменений";
  byId("ring-save").disabled = !dirty || ringView.busy;
  byId("ring-discard").disabled = !dirty || ringView.busy;
  byId("ring-defaults").disabled = ringView.busy || !ringView.data || ringSame(ringView.draft, ringDefaultDraft());
}
function renderRing() {
  const data = ringView.data, draft = ringView.draft;
  if (!data || !draft) return;
  const painter = data.painter || {}, [stateName, on, stateText] = ringPainterText(painter);
  const badge = byId("ring-state"); badge.textContent = stateName; badge.classList.toggle("on", on);
  byId("ring-state-text").textContent = stateText; byId("ring-state-text").title = stateText;
  const toggle = byId("ring-painter-toggle");
  toggle.hidden = !painter.installed;
  toggle.textContent = painter.stopped ? "Запустить led-painter" : "Остановить led-painter";
  toggle.dataset.run = painter.stopped ? "1" : "";
  byId("ring-enabled").checked = draft.enabled;
  byId("ring-brightness").value = draft.brightness; byId("ring-brightness-value").textContent = draft.brightness + "%";
  byId("ring-offset").value = draft.offset; byId("ring-offset-value").textContent = String(draft.offset);
  byId("ring-fade").value = draft.fade_ms; byId("ring-fade-value").textContent = draft.fade_ms ? ringSeconds(draft.fade_ms) : "сразу";
  byId("ring-mirror").checked = draft.mirror; byId("ring-gamma").checked = draft.gamma;
  for (const id of ["ring-show-start", "ring-show-turn"]) byId(id).disabled = !ringCanShow();
  if (!ringCanShow()) ringLiveStop(false);
  renderRingEditor(); renderRingPresets(); renderRingEvents(); renderRingPersonas();
  const problems = [data.load_error, painter.config_error ? "led-painter не смог прочитать правила: " + painter.config_error : ""].filter(Boolean);
  const notice = byId("ring-problem"); notice.textContent = problems.join(" "); notice.hidden = !problems.length;
  ringSaveBar();
  if (!ringView.raf) ringView.raf = requestAnimationFrame(ringTick);
}

async function loadRing(reportError = true) {
  try {
    const data = await request("/diagnostics/api/ring");
    const keep = ringDirty();
    ringView.data = data;
    if (!keep) ringView.draft = ringClone(data.config);
    // The rule list is optional: without it only saved per-rule colours are shown.
    try { const routing = await request("/diagnostics/api/routing"); ringView.rules = (routing.saved?.rules || []).filter(rule => rule.route === "llm").map(rule => rule.name); } catch (_) { /* keep the previous list */ }
    renderRing();
  } catch (error) { if (reportError) message("ring-message", error.message, true); }
}

async function saveRing(event) {
  event.preventDefault();
  if (!ringDirty() || ringView.busy) return;
  ringView.busy = true; ringSaveBar();
  try {
    ringView.data = await post("/diagnostics/api/ring", { config: ringView.draft });
    ringView.draft = ringClone(ringView.data.config);
    message("ring-message", ringCanShow() ? "Правила сохранены. Колонка применит их в течение секунды." : "Правила сохранены. Они начнут действовать, когда заработает led-painter v6.");
  } catch (error) { message("ring-message", error.message, true); }
  finally { ringView.busy = false; renderRing(); }
}

async function toggleRingPainter() {
  const button = byId("ring-painter-toggle"), run = button.dataset.run === "1";
  button.disabled = true;
  try {
    ringView.data = await post("/diagnostics/api/ring/painter", { run });
    message("ring-message", run ? "led-painter запустится в течение десяти секунд. Нажмите «Обновить состояние», чтобы увидеть результат." : "led-painter остановится в течение десяти секунд и вернёт кольцо Алисе.");
    renderRing();
  } catch (error) { message("ring-message", error.message, true); }
  finally { button.disabled = false; }
}

// A white mark on the real ring to find where it starts and which way it runs.
async function ringShowMark(turning) {
  const look = ringMakeLook({ colors: [{ at: 0, color: "#FFFFFF" }], shape: turning ? "comet" : "arc", count: 1, size: turning ? 30 : 5, rotate: { on: turning, period_ms: 4000, dir: 1 } });
  if (await ringSend({ scene: look, seconds: 8, ...ringWiring() }))
    message("ring-message", turning ? "На колонке восемь секунд бежит белый огонёк. Если он идёт против часовой стрелки, включите «Сегменты идут в обратную сторону»." : "На колонке восемь секунд горит белая точка: это начало кольца. Двигайте «Сдвиг начала», пока она не встанет туда, где вам удобно, например спереди.");
}

// The panel next to the ring: the look of a moment, events, per-rule colours, fitting.
function ringShowTab(tab) {
  for (const node of byId("ring-tabs").children) node.setAttribute("aria-selected", String(node.dataset.tab === tab));
  for (const pane of document.querySelectorAll("#ring .ring-pane")) pane.hidden = pane.dataset.pane !== tab;
}
function setupRing() {
  if (!byId("ring-form")) return;
  const edit = (id, kind, apply) => byId(id).addEventListener(kind, event => { apply(event.target); ringView.redraw = true; ringSaveBar(); ringLiveSoon(); });
  byId("ring-form").addEventListener("submit", saveRing);
  edit("ring-enabled", "change", node => { ringView.draft.enabled = node.checked; });
  edit("ring-brightness", "input", node => { ringView.draft.brightness = Number(node.value); byId("ring-brightness-value").textContent = node.value + "%"; });
  edit("ring-offset", "input", node => { ringView.draft.offset = Number(node.value); byId("ring-offset-value").textContent = node.value; });
  edit("ring-fade", "input", node => { ringView.draft.fade_ms = Number(node.value); byId("ring-fade-value").textContent = ringView.draft.fade_ms ? ringSeconds(ringView.draft.fade_ms) : "сразу"; });
  edit("ring-mirror", "change", node => { ringView.draft.mirror = node.checked; });
  edit("ring-gamma", "change", node => { ringView.draft.gamma = node.checked; });
  byId("ring-show-start").addEventListener("click", () => ringShowMark(false));
  byId("ring-show-turn").addEventListener("click", () => ringShowMark(true));
  byId("ring-discard").addEventListener("click", () => { ringView.draft = ringClone(ringView.data.config); message("ring-message"); renderRing(); ringLiveSoon(); });
  byId("ring-defaults").addEventListener("click", () => { ringView.draft = ringDefaultDraft(); message("ring-message", "Подставлены значения по умолчанию. Сохраните, чтобы применить."); renderRing(); ringLiveSoon(); });
  byId("ring-refresh").addEventListener("click", () => { message("ring-message"); loadRing(); });
  byId("ring-painter-toggle").addEventListener("click", toggleRingPainter);
  byId("ring-play").addEventListener("click", ringPlay);
  byId("ring-pause").addEventListener("click", () => { ringView.paused = !ringView.paused; ringStage(); });
  byId("ring-live").addEventListener("change", event => { if (event.target.checked) ringLiveStart(); else ringLiveStop(); });
  byId("ring-preset-add").addEventListener("click", ringAddPreset);
  byId("ring-preset-name").addEventListener("keydown", event => { if (event.key === "Enter") { event.preventDefault(); ringAddPreset(); } if (event.key === "Escape") byId("ring-preset-form").hidden = true; });
  byId("ring-canvas").addEventListener("pointerdown", event => {
    if (!ringView.draft || !ringOnRing()) return;
    const box = byId("ring-stage").getBoundingClientRect(), distance = Math.hypot(event.clientX - box.left - box.width / 2, event.clientY - box.top - box.height / 2) / box.width;
    if (Math.abs(distance - ringGeo.ring) < .05) {
      const stops = ringLook().colors, before = stops.length;
      ringAddStop(stops, ringAngle(event), ringSceneHooks);
      if (stops.length > before) ringSceneHooks.tap(stops.length - 1);
    } else ringClosePop();
  });
  document.addEventListener("pointerdown", event => {
    if (!ringView.pop || event.target.closest("#ring-pop, #ring-handles, #ring-canvas")) return;
    ringClosePop();
  });
  document.addEventListener("keydown", event => { if (event.key === "Escape" && ringView.pop && state.page === "ring") ringClosePop(); });
  byId("ring-tabs").addEventListener("click", event => {
    const tab = event.target.closest("[data-tab]");
    if (tab) ringShowTab(tab.dataset.tab);
  });
  window.addEventListener("resize", () => { ringView.redraw = true; ringPlacePop(); });
  // A preview must not outlive the page that asked for it.
  document.addEventListener("visibilitychange", () => { if (document.hidden) ringLiveStop(); });
  window.addEventListener("pagehide", () => ringLiveStop());
}
