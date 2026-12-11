#!/usr/bin/env node
// Снимки вкладок форка «Форк», «Кольцо» и «Экран» для station-max/README.md.
// Bridge работает на loopback с тестовыми настройками; led-painter вне колонки
// не запускается, поэтому его состояние подставляет сценарий. screen-painter
// собирается из station-max/screen-painter, экран «Дракончик» лежит в fixtures/.
// Ответ GitHub о релизах форка тоже подставной.
import assert from "node:assert/strict";
import { spawn, spawnSync } from "node:child_process";
import { once } from "node:events";
import { copyFile, mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { createServer } from "node:http";
import { tmpdir } from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { setTimeout as delay } from "node:timers/promises";
import { chromium } from "playwright";

const HOST = "127.0.0.1";
const HERE = path.dirname(fileURLToPath(import.meta.url));
const ROOT = path.resolve(HERE, "../..");
const UPDATE = {
  repository: "https://github.com/TDPDragon/quasar-bridge", current: "v0.8.2-maxfork.6.0", newer: true, error: "", unsupported: "", rollback: "v0.8.2-maxfork.5",
  checked_at: "2026-12-11T09:30:00Z",
  latest: { tag: "v0.8.2-maxfork.6.1", url: "https://github.com/TDPDragon/quasar-bridge/releases",
    notes: "- **Пример списка изменений.** Здесь панель показывает раздел версии из CHANGELOG.md.\n- **Откат.** Если новая версия не запустится за минуту, колонка вернёт прежнюю." },
};

async function unusedPort() {
  const probe = createServer();
  probe.listen(0, HOST);
  await once(probe, "listening");
  const { port } = probe.address();
  await new Promise(resolve => probe.close(resolve));
  return port;
}

const look = (colors, shape, extra = {}) => ({
  owner: "mine", colors, spread: "ring", cycle_ms: 6000, shape, count: 1, size: 35,
  rotate: { on: false, period_ms: 3000, dir: 1 }, breathe: { on: false, period_ms: 3000, depth: 80 },
  sparkle: { on: false, amount: 50 }, level: 100, ...extra,
});

const RULES = {
  version: 2, enabled: true, brightness: 90, fade_ms: 320, gamma: false, offset: 0, mirror: false,
  scenes: {
    llm_thinking: look([{ at: 0, color: "#7C4DFF" }, { at: 0.5, color: "#00E5FF" }, { at: 1, color: "#7C4DFF" }], "comet",
      { count: 2, size: 40, rotate: { on: true, period_ms: 1800, dir: 1 } }),
    llm_speaking: look([{ at: 0, color: "#00C853" }, { at: 0.35, color: "#00BFA5" }, { at: 0.7, color: "#2979FF" }, { at: 1, color: "#00C853" }], "full",
      { rotate: { on: true, period_ms: 5000, dir: 1 }, breathe: { on: true, period_ms: 2400, depth: 35 } }),
    llm_followup: look([{ at: 0, color: "#2979FF" }], "arc", { count: 3, size: 12, breathe: { on: true, period_ms: 3000, depth: 70 } }),
  },
  events: {
    llm_error: { on: true, effect: "flash", color: "#FF1744", level: 100 },
    tool_call: { on: true, effect: "sweep", color: "#FFC400", level: 90 },
  },
  personas: { slysh: { colors: [{ at: 0, color: "#FF6D00" }, { at: 1, color: "#FF1744" }] } },
  presets: [{ name: "Мята и сирень", look: look([{ at: 0, color: "#1DE9B6" }, { at: 0.5, color: "#B388FF" }, { at: 1, color: "#1DE9B6" }], "full", { rotate: { on: true, period_ms: 8000, dir: -1 } }) }],
};

async function capture(binary, output) {
  const temp = await mkdtemp(path.join(tmpdir(), "quasar-fork-screenshots-"));
  let bridge, browser;
  try {
    const bridgePort = await unusedPort();
    let panelPort = await unusedPort();
    while (panelPort === bridgePort) panelPort = await unusedPort();
    const config = path.join(temp, "config.json");
    const speakerConfig = path.join(temp, "quasar.cfg");
    await writeFile(speakerConfig, JSON.stringify({ common: { deviceType: "yandexstation_2", softwareVersion: "1.2.3.4" } }));
    await writeFile(path.join(temp, "led.json"), JSON.stringify(RULES), { mode: 0o644 });
    // «Экран»: screen-painter для этой машины, настройки и экран «Дракончик».
    const built = spawnSync("go", ["build", "-o", path.join(temp, "screen-painter"), "."], { cwd: path.join(ROOT, "station-max/screen-painter"), stdio: "inherit" });
    assert.equal(built.status, 0, "screen-painter did not build");
    await mkdir(path.join(temp, "screen-library"));
    await copyFile(path.join(HERE, "fixtures/screen.json"), path.join(temp, "screen.json"));
    await copyFile(path.join(HERE, "fixtures/screen-dragon.json"), path.join(temp, "screen-library/dragon.json"));
    await writeFile(config, JSON.stringify({
      listen: `${HOST}:${bridgePort}`,
      upstream: `ws://${HOST}:9/uni.ws`,
      mode: "hybrid",
      diagnostics: { port: panelPort, network_access: false },
      llm_base_url: `http://${HOST}:9/v1`,
      llm_model: "demo-model",
      airplay: { disabled: true },
      assistant_tools: { enabled: false },
      soundcloud: { disabled: true },
      tts_replacements: { "ChatGPT": "чат джи пи ти", "Wi-Fi": "вай-фай", "HDMI": "эйч ди эм ай" },
      routing: {
        default_route: "yandex",
        rules: [
          { name: "podskazhi", route: "llm", match: { contains_any: ["подскажи"] } },
          { name: "slysh", route: "llm", match: { contains_any: ["слышь"] } },
        ],
      },
    }), { mode: 0o600 });
    bridge = spawn(binary, ["-config", config, "-speaker-config", speakerConfig], { cwd: temp, stdio: ["ignore", "inherit", "inherit"], env: { ...process.env, QUASAR_SCREEN_DIR: temp } });
    await once(bridge, "spawn");

    const url = `http://${HOST}:${panelPort}/diagnostics/`;
    let ready = false;
    for (let attempt = 0; attempt < 50 && !ready; attempt++) {
      assert.equal(bridge.exitCode, null, "Bridge exited before serving its diagnostics");
      const result = await fetch(url + "api/status", { signal: AbortSignal.timeout(1000) }).catch(() => undefined);
      ready = Boolean(result?.ok && (await result.json()).status === "ok");
      if (!ready) await delay(100);
    }
    assert.ok(ready, "Bridge diagnostics did not become ready");

    await mkdir(output, { recursive: true });
    browser = await chromium.launch({ headless: true, channel: process.env.PLAYWRIGHT_CHANNEL || undefined });
    const page = await browser.newPage({ viewport: { width: 1280, height: 1000 }, deviceScaleFactor: 2, locale: "ru-RU", timezoneId: "UTC" });
    const pageErrors = [];
    page.on("pageerror", error => pageErrors.push(error.message));
    await page.route("**/diagnostics/api/ring", async route => {
      if (route.request().method() !== "GET") return route.continue();
      const response = await route.fetch();
      const data = await response.json();
      data.painter = { installed: true, running: true, stopped: false, version: "v6", scene: "idle", rule: "", config_error: "", updated: new Date().toISOString() };
      await route.fulfill({ response, json: data });
    });

    await page.route("**/diagnostics/api/fork/update*", route => route.request().method() === "GET" ? route.fulfill({ json: UPDATE }) : route.continue());

    await page.emulateMedia({ colorScheme: "light" });
    await page.goto(url + "#fork");
    await page.locator("#fork").waitFor();
    await page.locator("#fork-fields input").first().waitFor();
    await page.locator("#fork-status-section").waitFor();
    await delay(300);
    await page.setViewportSize({ width: 1280, height: 1080 });
    await page.screenshot({ path: path.join(output, "web-panel-fork.png"), animations: "disabled" });
    await page.locator("#fork-update-new").waitFor();
    await page.locator("#fork-update").screenshot({ path: path.join(output, "web-panel-fork-update.png"), animations: "disabled" });

    for (const scheme of ["dark", "light"]) {
      await page.emulateMedia({ colorScheme: scheme });
      await page.setViewportSize({ width: 1280, height: 1960 });
      await page.goto(url + "#screen");
      await page.locator("#screen").waitFor();
      await delay(2500);
      await page.evaluate(() => scrollTo(0, 0));
      await page.screenshot({ path: path.join(output, scheme === "dark" ? "web-panel-screen-dark.png" : "web-panel-screen.png"), animations: "disabled" });
    }
    await page.emulateMedia({ colorScheme: "dark" });
    await page.locator("#screen-form").screenshot({ path: path.join(output, "web-panel-screen-editor.png"), animations: "disabled" });
    await page.emulateMedia({ colorScheme: "light" });
    await page.locator("#screen-scenes").scrollIntoViewIfNeeded();
    await page.locator("#screen-scenes").screenshot({ path: path.join(output, "web-panel-screen-scenes.png"), animations: "disabled" });
    await page.setViewportSize({ width: 1280, height: 1120 });

    for (const scheme of ["dark", "light"]) {
      await page.emulateMedia({ colorScheme: scheme });
      await page.goto(url + "#ring");
      await page.locator("#ring-stage").waitFor();
      await page.locator("#ring-scenes button").nth(3).click();
      await page.mouse.move(5, 5);
      await page.evaluate(() => scrollTo(0, 0));
      await delay(1500);
      const name = scheme === "dark" ? "web-panel-ring-dark.png" : "web-panel-ring.png";
      await page.screenshot({ path: path.join(output, name) });
    }
    await page.setViewportSize({ width: 390, height: 844 });
    await page.goto(url + "#ring");
    await page.locator("#ring-stage").waitFor();
    await delay(1000);
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), "ring exceeds mobile width");
    assert.deepEqual(pageErrors, []);
  } finally {
    await browser?.close();
    if (bridge?.pid && bridge.exitCode === null && bridge.signalCode === null) {
      const exited = once(bridge, "exit");
      bridge.kill();
      await exited;
    }
    await rm(temp, { recursive: true, force: true });
  }
}

const [, , binary, output] = process.argv;
if (!binary || !output || process.argv.length !== 4) {
  console.error("Usage: node fork.mjs <quasar-bridge-binary> <output-directory>");
  process.exitCode = 2;
} else {
  await capture(path.resolve(binary), path.resolve(output));
}
