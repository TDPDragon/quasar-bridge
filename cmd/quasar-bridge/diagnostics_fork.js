"use strict";

// Station Max fork page. It reuses the settings catalogue, drafts and save
// flow from app.js; only the layout and the inverted "disabled" switches live here.
const forkLabels = {
  "soundcloud.disabled": "SoundCloud", "soundcloud.request_timeout_ms": "Тайм-аут SoundCloud, мс",
  "fkcensor.disabled": "FkCensor", "fkcensor.refresh_minutes": "Обновление каталога, мин", "fkcensor.request_timeout_ms": "Тайм-аут FkCensor, мс",
  "smarttube.disabled": "ТВ-приложения", "smarttube.intent_delay_ms": "Пауза между командами, мс",
  tts_replacements: "Замены при озвучивании"
};
// Checked means "feature on", so the stored *.disabled value is the opposite.
const invertedSettings = new Set(["soundcloud.disabled", "fkcensor.disabled", "smarttube.disabled"]);
const forkHelp = {
  "soundcloud.disabled": "Включает и выключает поиск музыки в SoundCloud.",
  "fkcensor.disabled": "Включает и выключает каталог версий треков без цензуры.",
  "smarttube.disabled": "Включает и выключает голосовой запуск видео и фильмов на телевизоре."
};
const forkFeatures = [
  { id: "soundcloud", title: "SoundCloud", toggle: "soundcloud.disabled", fields: ["soundcloud.request_timeout_ms"],
    text: "Bridge ищет трек в SoundCloud и играет его на колонке. Перед ответом Яндекс Музыки Bridge ждёт проверку SoundCloud: если музыка по обычным командам запускается с задержкой или не запускается, выключите эту функцию." },
  { id: "fkcensor", title: "FkCensor", toggle: "fkcensor.disabled", fields: ["fkcensor.refresh_minutes", "fkcensor.request_timeout_ms"],
    text: "Подменяет треки версиями без цензуры из каталога FkCensor. Каталог скачивается из интернета и обновляется по расписанию." },
  { id: "tv", title: "SmartTube, Zona и LazyMedia", toggle: "smarttube.disabled", fields: ["smarttube.intent_delay_ms"],
    text: "Голосовой запуск видео в SmartTube и фильмов в Zona и LazyMedia на устройстве с экраном. Адрес устройства и имена приложений задаются в файле настроек." },
  { id: "tts", title: "Замены при озвучивании", toggle: "", fields: ["tts_replacements"],
    text: "Слова, которые Bridge заменяет в ответе модели перед озвучиванием. Слева то, что пришло от модели, справа то, что произнесёт колонка." }
];
const forkPaths = new Set(forkFeatures.flatMap(feature => [feature.toggle, ...feature.fields].filter(Boolean)));

function forkValue(setting) {
  if (state.drafts.has(setting.path)) return state.drafts.get(setting.path) === "true";
  return setting.effective === true;
}
function forkBadge(feature) {
  const setting = feature.toggle && state.settings.get(feature.toggle);
  if (!setting) return null;
  const on = !forkValue(setting);
  const badge = element("span", "fork-state" + (on ? " on" : ""), on ? "Включено" : "Отключено");
  if (isDirty(setting)) badge.textContent += ", не сохранено";
  else if (setting.pending) badge.textContent += ", ещё не действует";
  return badge;
}
function renderFork() {
  const host = byId("fork-fields");
  if (!host) return;
  // Offset the control ids so they never collide with the settings page.
  let index = 1000;
  const cards = [];
  for (const feature of forkFeatures) {
    const settings = [feature.toggle, ...feature.fields].filter(Boolean).map(path => state.settings.get(path)).filter(Boolean);
    if (!settings.length) continue;
    const card = element("section", "surface fork-card"); card.dataset.feature = feature.id;
    const head = element("div", "section-heading");
    head.append(element("h3", "", feature.title));
    const badge = forkBadge(feature); if (badge) head.append(badge);
    card.append(head, element("p", "muted fork-text", feature.text), ...settings.map(setting => settingRow(setting, index++)));
    cards.push(card);
  }
  host.replaceChildren(...cards);
  if (!cards.length) host.append(element("p", "notice", state.config ? "Эта сборка Bridge не сообщает настроек форка." : "Загружаем настройки…"));
  renderForkStatus();
  updateForkSummary();
}
function renderForkStatus() {
  const list = byId("fork-status");
  if (!list) return;
  const fork = state.status?.fork;
  if (!fork) { list.replaceChildren(); byId("fork-status-section").hidden = true; return; }
  byId("fork-status-section").hidden = false;
  const whisperSource = fork.whisper_env?.set ? "QUASAR_AUTO_WHISPER=" + fork.whisper_env.value : "QUASAR_AUTO_WHISPER не задана";
  const rows = [
    ["Детектор шёпота форка", fork.whisper_detector ? "Включён" : "Отключён", whisperSource],
    ["Акустическое распознавание шёпота", fork.whisper_acoustic ? "Включено" : "Отключено", whisperSource],
    ["Потоковый ответ модели по предложениям", fork.llm_stream ? "Включён" : "Отключён", "QUASAR_LLM_STREAM"],
    ["Отдельная модель для запросов с инструментами", fork.assistant_model || "Не задана", "assistant_model в файле модели"]
  ];
  list.replaceChildren(...rows.map(([name, value, source]) => {
    const row = element("div");
    const term = element("dt", "", name); term.append(element("code", "setting-path", source));
    row.append(term, element("dd", "", value));
    return row;
  }));
}
function updateForkSummary() {
  if (!byId("fork-save")) return;
  const count = dirtySettings().length;
  const config = state.config;
  const pending = config?.pending?.length || 0;
  byId("fork-dirty").textContent = count ? "Несохранённых изменений: " + count : "Нет несохранённых изменений";
  byId("fork-pending").textContent = config?.restart_scheduled ? "Перезапуск запланирован, ждём новый процесс Bridge." : pending ? "Сохранено в файл, но ещё не действует: " + pending + ". Нужен перезапуск Bridge." : "";
  byId("fork-save").disabled = !count || state.configBusy || config?.restart_scheduled;
  byId("fork-discard").disabled = !count || state.configBusy;
  byId("fork-restart").disabled = !config || state.configBusy || config.restart_scheduled;
  byId("fork-restart").classList.toggle("primary", Boolean(pending) && !count);
  byId("fork-confirm-restart").disabled = state.configBusy;
}
function setupFork() {
  Object.assign(settingLabels, forkLabels);
  byId("fork-form").addEventListener("submit", saveConfig);
  byId("fork-form").addEventListener("input", () => {
    // Redraw only the state badges; redrawing the rows would drop focus.
    for (const feature of forkFeatures) {
      const card = document.querySelector('.fork-card[data-feature="' + feature.id + '"]');
      const badge = forkBadge(feature);
      if (card && badge) card.querySelector(".fork-state")?.replaceWith(badge);
    }
  });
  byId("fork-discard").addEventListener("click", () => { state.drafts.clear(); renderSettings(); configMessage("Несохранённые правки отменены."); });
  byId("fork-refresh").addEventListener("click", () => { configMessage(); loadConfig(); loadStatus(true); });
  byId("fork-restart").addEventListener("click", () => { byId("fork-restart-confirmation").hidden = false; byId("fork-confirm-restart").focus(); });
  byId("fork-cancel-restart").addEventListener("click", () => { byId("fork-restart-confirmation").hidden = true; byId("fork-restart").focus(); });
  byId("fork-confirm-restart").addEventListener("click", () => applyConfig("restart"));
  setupForkUpdate();
}

// «Версия форка»: releases of TDPDragon/quasar-bridge, installed by the speaker itself.
const forkUpdate = { data: null, timer: 0, waitingSince: 0, busy: false };
const forkUpdatePhases = {
  scheduled: "Готовим обновление…", saving: "Сохраняем текущую версию для отката…",
  swapping: "Меняем файлы и перезапускаем Bridge…", rolling_back: "Новая версия не запустилась, возвращаем прежнюю…"
};
function forkNotesText(notes) {
  return notes.split("\n").map(line => line.replace(/\*\*/g, "").replace(/`/g, "").replace(/^\s*[-*]\s+/, "• ")).join("\n").trim();
}
function renderForkUpdate() {
  const data = forkUpdate.data;
  if (!data) return;
  byId("fork-update-current").textContent = "Сейчас стоит " + data.current + (data.checked_at && !data.checked_at.startsWith("0001") ? ". Проверено " + timeText(data.checked_at) + "." : ".");
  const latest = data.latest || {};
  const running = Boolean(data.running);
  const showNew = data.newer && !running;
  byId("fork-update-new").hidden = !showNew;
  if (showNew) {
    byId("fork-update-name").textContent = "Вышла " + latest.tag;
    byId("fork-update-notes").textContent = latest.notes ? forkNotesText(latest.notes) : "Список изменений есть на странице релиза.";
    byId("fork-update-link").href = latest.url;
    byId("fork-update-install").textContent = "Обновить до " + latest.tag + "…";
    byId("fork-update-install").disabled = Boolean(data.unsupported) || forkUpdate.busy;
  }
  const rollback = byId("fork-update-rollback");
  rollback.hidden = !data.rollback || running;
  rollback.textContent = "Вернуть " + data.rollback + "…";
  rollback.disabled = Boolean(data.unsupported) || forkUpdate.busy;
  byId("fork-update-check").disabled = forkUpdate.busy || running;
  const s = data.state;
  if (running) message("fork-update-message", forkUpdatePhases[s.phase] || "Обновляем…");
  else if (data.unsupported && data.newer) message("fork-update-message", data.unsupported, true);
  else if (data.error) message("fork-update-message", data.error, !/нет ни одного релиза/.test(data.error));
  else if (s && s.phase === "done" && s.to === data.current && Date.now() / 1000 - s.at < 600) message("fork-update-message", (s.kind === "rollback" ? "Вернули " : "Обновлено до ") + data.current + ".");
  else if (s && (s.phase === "rolled_back" || s.phase === "failed") && Date.now() / 1000 - s.at < 3600) message("fork-update-message", "Не получилось: " + s.message + ".", true);
  else if (!data.newer && latest.tag) message("fork-update-message", "Стоит последняя версия.");
  else message("fork-update-message");
}
async function loadForkUpdate(check) {
  try {
    forkUpdate.data = await request("/diagnostics/api/fork/update" + (check ? "?check=1" : ""), {}, 30000);
    forkUpdate.waitingSince = 0;
    renderForkUpdate();
    if (forkUpdate.data.running) forkUpdateWatch();
  } catch (error) {
    // While Bridge restarts the panel has nobody to ask: keep trying for two minutes.
    if (forkUpdate.waitingSince && Date.now() - forkUpdate.waitingSince < 120000) {
      message("fork-update-message", "Bridge перезапускается, ждём новый процесс…");
      forkUpdateWatch();
      return;
    }
    message("fork-update-message", error.message, true);
  }
}
function forkUpdateWatch() {
  window.clearTimeout(forkUpdate.timer);
  forkUpdate.timer = window.setTimeout(async () => {
    await loadForkUpdate(false);
    if (!forkUpdate.data?.running && !forkUpdate.waitingSince) loadStatus(false);
  }, 3000);
}
async function forkUpdateAction(action) {
  forkUpdate.busy = true; renderForkUpdate();
  byId("fork-update-confirm").hidden = true;
  message("fork-update-message", action === "install" ? "Скачиваем и проверяем релиз…" : "Готовим откат…");
  try {
    await post("/diagnostics/api/fork/update", { action }, 600000);
    forkUpdate.waitingSince = Date.now();
    forkUpdate.busy = false;
    message("fork-update-message", forkUpdatePhases.scheduled);
    forkUpdateWatch();
  } catch (error) {
    forkUpdate.busy = false;
    renderForkUpdate();
    message("fork-update-message", error.message, true);
  }
}
function setupForkUpdate() {
  let pending = "install";
  const ask = (action, title, button) => {
    pending = action;
    byId("fork-update-confirm-title").textContent = title;
    byId("fork-update-go").textContent = button;
    byId("fork-update-confirm").hidden = false;
    byId("fork-update-go").focus();
  };
  byId("fork-update-check").addEventListener("click", () => { message("fork-update-message", "Спрашиваем GitHub…"); loadForkUpdate(true); });
  byId("fork-update-install").addEventListener("click", () => ask("install", "Обновить Bridge до " + forkUpdate.data.latest.tag + "?", "Обновить"));
  byId("fork-update-rollback").addEventListener("click", () => ask("rollback", "Вернуть " + forkUpdate.data.rollback + "?", "Вернуть"));
  byId("fork-update-cancel").addEventListener("click", () => { byId("fork-update-confirm").hidden = true; });
  byId("fork-update-go").addEventListener("click", () => forkUpdateAction(pending));
}
