"use strict";

// LED ring page for the Station Max fork. The rules are stored in led.json next
// to the Bridge config; led-painter on the speaker rereads the file by itself,
// so saving applies at once and never restarts Bridge.
const ringScenes = [
  { id: "idle", title: "Тишина", text: "Колонка молчит и никого не слушает.", effects: ["alice", "solid", "breathe", "spin"] },
  { id: "alice_active", title: "Алиса", text: "Алиса услышала своё имя, слушает, отвечает, показывает громкость или таймер.", effects: ["alice", "recolor", "solid", "breathe", "spin", "off"] },
  { id: "llm_thinking", title: "Нейросеть думает", text: "Фраза ушла нейросети, ответа ещё нет. В это время звучит «секунду…».", effects: ["alice", "recolor", "solid", "breathe", "spin", "off"] },
  { id: "llm_speaking", title: "Нейросеть отвечает", text: "Ответ нейросети озвучивается.", effects: ["alice", "recolor", "solid", "breathe", "spin", "off"] },
  { id: "llm_followup", title: "Нейросеть ждёт продолжения", text: "После ответа колонка несколько секунд слушает без слова активации.", effects: ["alice", "recolor", "solid", "breathe", "spin", "off"] }
];
const ringEvents = [
  { id: "llm_error", title: "Нейросеть не ответила", text: "Запрос к нейросети закончился ошибкой или не уложился во время.", color: "#FF3B30" },
  { id: "tool_call", title: "Нейросеть вызвала инструмент", text: "Поиск, умный дом, музыка и другие инструменты, которые нейросеть запускает сама.", color: "#5AC8FA" },
  { id: "music_start", title: "Алиса включила музыку", text: "Колонка получила команду начать воспроизведение.", color: "#FF2D92" },
  { id: "whisper", title: "Ответ шёпотом", text: "Bridge распознал шёпот и отвечает тихим голосом.", color: "#8E8E93" },
  { id: "bridge_start", title: "Bridge запустился", text: "После перезапуска Bridge или перезагрузки колонки.", color: "#0BDA51" }
];
const ringEffectNames = { alice: "Как у Яндекса, не трогать", recolor: "Анимация Алисы в своём цвете", solid: "Ровный цвет", breathe: "Дыхание", spin: "Бегущий огонёк", off: "Погасить" };
const ringSceneTitle = Object.fromEntries(ringScenes.map(scene => [scene.id, scene.title]));
const ringView = { data: null, draft: null, rules: [], busy: false, sim: { kind: "scene", look: null, caption: "", started: 0, frame: 0 } };

function ringClone(value) { return JSON.parse(JSON.stringify(value)); }
// Key order differs between the server and local edits, so compare with sorted keys.
function ringText(value) {
  if (Array.isArray(value)) return "[" + value.map(ringText).join(",") + "]";
  if (value && typeof value === "object") return "{" + Object.keys(value).sort().map(key => JSON.stringify(key) + ":" + ringText(value[key])).join(",") + "}";
  return JSON.stringify(value) ?? "null";
}
function ringSame(left, right) { return ringText(left) === ringText(right); }
function ringDirty() { return Boolean(ringView.data && ringView.draft && !ringSame(ringView.draft, ringView.data.config)); }
function ringPainterReady() { const painter = ringView.data?.painter; return Boolean(painter?.running && painter.version); }
function ringField(label, control, className) {
  const wrap = element("label", className || "");
  wrap.append(element("span", "", label), control);
  return wrap;
}
function ringInput(type, value, attributes = {}) {
  const input = element("input");
  input.type = type;
  for (const [name, attribute] of Object.entries(attributes)) input.setAttribute(name, attribute);
  input.value = value;
  return input;
}

// The small ring in the header mimics what led-painter draws, so a look can be
// judged before it is sent to the speaker.
function ringHex(color) {
  const value = /^#[0-9a-f]{6}$/i.test(color || "") ? parseInt(color.slice(1), 16) : 0x0bda51;
  return [value >> 16 & 255, value >> 8 & 255, value & 255];
}
function ringSimLevels(look, elapsed) {
  const count = 24, levels = new Array(count).fill(0), level = (look.level || 100) / 100;
  if (look.kind === "flash") {
    const period = look.speed_ms || 350;
    return levels.fill(elapsed % period < period / 2 ? level : 0);
  }
  const period = look.speed_ms || 3000, phase = elapsed % period / period;
  for (let index = 0; index < count; index++) {
    let value = 0;
    if (look.effect === "solid") value = 1;
    else if (look.effect === "breathe") value = .12 + .88 * (.5 - .5 * Math.cos(2 * Math.PI * phase));
    else if (look.effect === "spin") { const tail = 1 - ((phase * count - index + 2 * count) % count) / (count / 3); value = tail > 0 ? tail * tail : 0; }
    // Alice's own animation is only sketched here: a slow wave around the ring.
    else if (look.effect === "recolor" || look.effect === "alice") value = .35 + .65 * (.5 + .5 * Math.sin(2 * Math.PI * (elapsed / 1400 - index / count)));
    levels[index] = value * level;
  }
  return levels;
}
function ringSimDraw(time) {
  const sim = ringView.sim, host = byId("ring-sim");
  sim.frame = 0;
  if (!host || state.page !== "ring" || !sim.look) return;
  if (!sim.started) sim.started = time;
  const elapsed = time - sim.started, look = sim.look;
  if (look.kind === "flash" && elapsed >= (look.count || 2) * (look.speed_ms || 350)) { ringSimShow(sim.back?.look, sim.back?.caption); return; }
  const [red, green, blue] = look.effect === "alice" ? [150, 90, 255] : ringHex(look.color);
  const gain = (ringView.draft?.brightness || 100) / 100;
  ringSimLevels(look, elapsed).forEach((level, index) => {
    const dot = host.children[index];
    dot.setAttribute("fill", "rgb(" + red + "," + green + "," + blue + ")");
    dot.setAttribute("fill-opacity", String(Math.max(.06, Math.min(1, level * gain))));
  });
  sim.frame = window.requestAnimationFrame(ringSimDraw);
}
function ringSimShow(look, caption) {
  const sim = ringView.sim;
  if (!look) return;
  if (look.kind !== "flash") sim.back = { look, caption };
  sim.look = look; sim.caption = caption; sim.started = 0;
  byId("ring-sim-caption").textContent = caption;
  if (!sim.frame) sim.frame = window.requestAnimationFrame(ringSimDraw);
}
function ringSimSetup() {
  const host = byId("ring-sim");
  for (let index = 0; index < 24; index++) {
    const angle = 2 * Math.PI * index / 24 - Math.PI / 2;
    const dot = document.createElementNS("http://www.w3.org/2000/svg", "circle");
    dot.setAttribute("cx", (60 + 44 * Math.cos(angle)).toFixed(2)); dot.setAttribute("cy", (60 + 44 * Math.sin(angle)).toFixed(2)); dot.setAttribute("r", "4.6");
    dot.setAttribute("fill", "rgb(11,218,81)"); dot.setAttribute("fill-opacity", ".06");
    host.append(dot);
  }
}
function ringSceneLook(id) { return { ...ringView.draft.scenes[id] }; }
function ringShowScene(id) { ringSimShow(ringSceneLook(id), ringSceneTitle[id] + " · " + ringEffectNames[ringView.draft.scenes[id].effect]); }

async function ringPreview(payload, button) {
  if (!ringPainterReady()) { message("ring-message", "Показать на колонке нельзя: led-painter не запущен. В панели вид показан на кольце вверху страницы."); return; }
  button.disabled = true;
  try {
    await post("/diagnostics/api/ring/preview", payload);
    message("ring-message", "Колонка показывает этот вид несколько секунд.");
  } catch (error) { message("ring-message", error.message, true); }
  finally { button.disabled = false; }
}

function ringSceneRow(scene) {
  const value = ringView.draft.scenes[scene.id], saved = ringView.data.config.scenes[scene.id];
  const row = element("div", "setting-row ring-row"); row.dataset.scene = scene.id;
  row.classList.toggle("dirty", !ringSame(value, saved));
  const info = element("div");
  info.append(element("span", "field-label", scene.title), element("p", "setting-description", scene.text));
  const editor = element("div", "setting-editor ring-controls");
  const effect = element("select"); effect.id = "ring-scene-" + scene.id; effect.setAttribute("aria-label", scene.title + ": что показывать");
  effect.append(...scene.effects.map(name => new Option(ringEffectNames[name], name)));
  effect.value = value.effect;
  effect.addEventListener("change", () => {
    const next = { effect: effect.value };
    if (effect.value !== "alice" && effect.value !== "off") {
      next.color = value.color || ringView.data.defaults.scenes.llm_speaking.color; next.level = value.level || 100;
      if (effect.value === "breathe" || effect.value === "spin") next.speed_ms = value.speed_ms || (effect.value === "spin" ? 1400 : 3000);
    }
    ringView.draft.scenes[scene.id] = next;
    renderRing(); ringShowScene(scene.id);
  });
  editor.append(ringField("Что показывать", effect, "ring-effect"));
  if (value.effect !== "alice" && value.effect !== "off") {
    const color = ringInput("color", value.color.toLowerCase());
    color.addEventListener("input", () => { value.color = color.value.toUpperCase(); ringShowScene(scene.id); ringSummary(); });
    color.addEventListener("change", renderRing);
    const levelText = element("output", "", value.level + "%");
    const level = ringInput("range", value.level, { min: 1, max: 100 });
    level.addEventListener("input", () => { value.level = Number(level.value); levelText.textContent = level.value + "%"; ringShowScene(scene.id); ringSummary(); });
    level.addEventListener("change", renderRing);
    const levelField = ringField("Яркость ", level); levelField.firstChild.append(levelText);
    editor.append(ringField("Цвет", color), levelField);
    if (value.effect === "breathe" || value.effect === "spin") {
      const speed = ringInput("number", (value.speed_ms / 1000).toFixed(1), { min: .2, max: 20, step: .1 });
      speed.addEventListener("change", () => {
        const seconds = Math.min(20, Math.max(.2, Number(speed.value) || 3));
        value.speed_ms = Math.round(seconds * 1000); renderRing(); ringShowScene(scene.id);
      });
      editor.append(ringField(value.effect === "spin" ? "Оборот, с" : "Вдох и выдох, с", speed));
    }
  }
  const show = element("button", "quiet", "Показать"); show.type = "button";
  show.disabled = value.effect === "alice";
  show.title = value.effect === "alice" ? "Эту сцену рисует сама Алиса" : "Показать на кольце колонки и в панели";
  show.addEventListener("click", () => { ringShowScene(scene.id); ringPreview({ scene: ringView.draft.scenes[scene.id], seconds: 5 }, show); });
  editor.append(show);
  row.append(info, editor);
  return row;
}

function ringEventRow(event) {
  const value = ringView.draft.flashes[event.id], saved = ringView.data.config.flashes[event.id];
  const row = element("div", "setting-row ring-row"); row.dataset.event = event.id;
  row.classList.toggle("dirty", !ringSame(value, saved));
  const info = element("div");
  info.append(element("span", "field-label", event.title), element("p", "setting-description", event.text));
  const editor = element("div", "setting-editor ring-controls");
  const toggle = element("input"); toggle.type = "checkbox"; toggle.id = "ring-event-" + event.id; toggle.checked = value.effect === "flash"; toggle.setAttribute("aria-label", event.title + ": мигнуть кольцом");
  toggle.addEventListener("change", () => {
    value.effect = toggle.checked ? "flash" : "none";
    if (toggle.checked && !value.color) value.color = event.color;
    renderRing();
    if (toggle.checked) ringSimShow({ kind: "flash", ...value }, event.title);
  });
  const toggleLabel = element("label", "switch-label ring-effect"); toggleLabel.append(toggle, element("span", "", "Мигнуть кольцом"));
  editor.append(toggleLabel);
  if (value.effect === "flash") {
    const color = ringInput("color", (value.color || event.color).toLowerCase());
    color.addEventListener("input", () => { value.color = color.value.toUpperCase(); ringSummary(); });
    color.addEventListener("change", renderRing);
    const count = ringInput("number", value.count, { min: 1, max: 10, step: 1 });
    count.addEventListener("change", () => { value.count = Math.min(10, Math.max(1, Math.round(Number(count.value)) || 2)); renderRing(); });
    const speed = ringInput("number", (value.speed_ms / 1000).toFixed(2), { min: .1, max: 3, step: .05 });
    speed.addEventListener("change", () => { value.speed_ms = Math.round(Math.min(3, Math.max(.1, Number(speed.value) || .35)) * 1000); renderRing(); });
    const show = element("button", "quiet", "Показать"); show.type = "button";
    show.addEventListener("click", () => { ringSimShow({ kind: "flash", ...value }, event.title); ringPreview({ flash: value }, show); });
    editor.append(ringField("Цвет", color), ringField("Вспышек", count), ringField("Одна вспышка, с", speed), show);
  }
  row.append(info, editor);
  return row;
}

function ringPersonaRow(rule) {
  const personas = ringView.draft.personas, own = Object.hasOwn(personas, rule);
  const row = element("div", "setting-row ring-row"); row.dataset.rule = rule;
  row.classList.toggle("dirty", personas[rule] !== ringView.data.config.personas[rule]);
  const info = element("div");
  info.append(element("span", "field-label", typeof ruleLabel === "function" ? ruleLabel(rule) : rule), element("code", "setting-path", rule));
  const editor = element("div", "setting-editor ring-controls");
  const toggle = element("input"); toggle.type = "checkbox"; toggle.checked = own; toggle.setAttribute("aria-label", rule + ": свой цвет");
  toggle.addEventListener("change", () => {
    if (toggle.checked) personas[rule] = ringView.draft.scenes.llm_speaking.color || ringView.data.defaults.scenes.llm_speaking.color;
    else delete personas[rule];
    renderRing();
  });
  const toggleLabel = element("label", "switch-label ring-effect"); toggleLabel.append(toggle, element("span", "", "Свой цвет для этого правила"));
  editor.append(toggleLabel);
  if (own) {
    const color = ringInput("color", personas[rule].toLowerCase());
    color.addEventListener("input", () => { personas[rule] = color.value.toUpperCase(); ringSummary(); });
    color.addEventListener("change", renderRing);
    editor.append(ringField("Цвет", color));
  }
  row.append(info, editor);
  return row;
}

function ringPainterText(painter) {
  if (!painter.installed) return ["Не установлен", false, "На колонке нет программы led-painter. Правила можно сохранить, но кольцо останется у Алисы."];
  if (painter.stopped) return ["Остановлен", false, "led-painter остановлен выключателем, кольцо у Алисы. После запуска сторож поднимет его в течение десяти секунд."];
  if (!painter.running) return ["Не запущен", false, "led-painter сейчас не работает. Сторож колонки запускает его в течение десяти секунд."];
  if (!painter.version) return ["Старая версия", false, "Работает старая версия led-painter: она красит только ход нейросети и эти правила не читает. Обновите led-painter на колонке."];
  return ["Работает", true, "led-painter " + painter.version + ". Сейчас на колонке: " + (ringSceneTitle[painter.scene] || painter.scene || "неизвестно").toLowerCase() + ". Сохранённые правила действуют сразу, Bridge перезапускать не нужно."];
}

function ringSummary() {
  const dirty = ringDirty();
  byId("ring-dirty").textContent = dirty ? "Есть несохранённые изменения" : "Нет несохранённых изменений";
  byId("ring-save").disabled = !dirty || ringView.busy;
  byId("ring-discard").disabled = !dirty || ringView.busy;
  byId("ring-defaults").disabled = ringView.busy || !ringView.data || ringSame(ringView.draft, ringView.data.defaults);
}

function renderRing() {
  const data = ringView.data, draft = ringView.draft;
  if (!data || !draft) return;
  const painter = data.painter || {}, [stateName, on, stateText] = ringPainterText(painter);
  const badge = byId("ring-state"); badge.textContent = stateName; badge.classList.toggle("on", on);
  byId("ring-state-text").textContent = stateText;
  const toggle = byId("ring-painter-toggle");
  toggle.hidden = !painter.installed;
  toggle.textContent = painter.stopped ? "Запустить led-painter" : "Остановить led-painter";
  toggle.dataset.run = painter.stopped ? "1" : "";
  byId("ring-enabled").checked = draft.enabled;
  byId("ring-brightness").value = draft.brightness;
  byId("ring-brightness-value").textContent = draft.brightness + "%";
  byId("ring-scenes").replaceChildren(...ringScenes.map(ringSceneRow));
  byId("ring-events").replaceChildren(...ringEvents.map(ringEventRow));
  const rules = [...new Set([...ringView.rules, ...Object.keys(draft.personas)])];
  byId("ring-personas").replaceChildren(...rules.map(ringPersonaRow));
  if (!rules.length) byId("ring-personas").append(element("p", "muted fork-text", "Правил, которые отправляют фразы нейросети, пока нет. Они создаются на странице «Маршрутизация»."));
  const problems = [data.load_error, painter.config_error ? "led-painter не смог прочитать правила: " + painter.config_error : ""].filter(Boolean);
  const notice = byId("ring-problem"); notice.textContent = problems.join(" "); notice.hidden = !problems.length;
  ringSummary();
  if (!ringView.sim.look) ringShowScene("llm_speaking");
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
  ringView.busy = true; ringSummary();
  try {
    ringView.data = await post("/diagnostics/api/ring", { config: ringView.draft });
    ringView.draft = ringClone(ringView.data.config);
    message("ring-message", ringPainterReady() ? "Правила сохранены. Колонка применит их в течение секунды." : "Правила сохранены. Они начнут действовать, когда заработает led-painter.");
  } catch (error) { message("ring-message", error.message, true); }
  finally { ringView.busy = false; renderRing(); }
}

async function toggleRingPainter() {
  const button = byId("ring-painter-toggle"), run = button.dataset.run === "1";
  button.disabled = true;
  try {
    ringView.data = await post("/diagnostics/api/ring/painter", { run });
    message("ring-message", run ? "led-painter запустится в течение десяти секунд. Нажмите «Обновить», чтобы увидеть состояние." : "led-painter остановится в течение десяти секунд и вернёт кольцо Алисе.");
    renderRing();
  } catch (error) { message("ring-message", error.message, true); }
  finally { button.disabled = false; }
}

function setupRing() {
  if (!byId("ring-form")) return;
  ringSimSetup();
  byId("ring-form").addEventListener("submit", saveRing);
  byId("ring-enabled").addEventListener("change", event => { ringView.draft.enabled = event.target.checked; ringSummary(); });
  byId("ring-brightness").addEventListener("input", event => { ringView.draft.brightness = Number(event.target.value); byId("ring-brightness-value").textContent = event.target.value + "%"; ringSummary(); });
  byId("ring-discard").addEventListener("click", () => { ringView.draft = ringClone(ringView.data.config); message("ring-message"); renderRing(); });
  byId("ring-defaults").addEventListener("click", () => { ringView.draft = ringClone(ringView.data.defaults); message("ring-message", "Подставлены значения по умолчанию. Сохраните, чтобы применить."); renderRing(); });
  byId("ring-refresh").addEventListener("click", () => { message("ring-message"); loadRing(); });
  byId("ring-painter-toggle").addEventListener("click", toggleRingPainter);
}
