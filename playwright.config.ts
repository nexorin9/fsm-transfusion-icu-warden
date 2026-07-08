// playwright.config.ts — M5 时序图 headless 截图配置（task #30）
//
// 配置目标：
//   - headless chromium（无头浏览器，飞检现场服务器/CI 友好）
//   - 截图输出目录: docs/（与 README 「时序图演示」章节引用保持一致）
//   - viewport: 1280×720（spec MVP 验收最小尺寸；timeline.html 实际渲染
//     高度可能 > 720，fullPage screenshot 会捕获整页）
//
// 当前 round 真实跑截图的脚本是 web/screenshot.py（用 Google Chrome
// headless，因为本地环境无 playwright Python/Node 包；本配置文件为
// 「未来在 Node 端用 @playwright/test 写 e2e 截图测试」预留入口）。
//
// 用法（未来可选安装 @playwright/test 后）：
//   cd fsm-transfusion-icu-warden
//   npx playwright install chromium
//   npx playwright test --grep @screenshot
//
// 详见 web/screenshot.py 与 web/screenshot_test.py。

import { defineConfig, devices } from '@playwright/test';

const SCREENSHOT_DIR = 'docs';
const VIEWPORT_WIDTH = 1280;
const VIEWPORT_HEIGHT = 720;

export default defineConfig({
  testDir: './e2e',
  outputDir: './test-results',

  // Headless：CI / 飞检现场服务器默认；本地调试图形界面可加 --headed
  fullyParallel: false,
  forbidOnly: !!process.env.CI,
  retries: process.env.CI ? 1 : 0,
  workers: 1,
  reporter: [['list']],

  use: {
    baseURL: 'http://127.0.0.1:5173',
    headless: true,

    // spec MVP：viewport 1280×720；fullPage screenshot 捕获整页高度
    viewport: { width: VIEWPORT_WIDTH, height: VIEWPORT_HEIGHT },
    fullPage: true,

    // 时序图 Mermaid / React Flow 渲染等待时间（毫秒）
    actionTimeout: 10_000,
    navigationTimeout: 30_000,

    trace: 'retain-on-failure',
    screenshot: 'only-on-failure',
    video: 'off',
  },

  // 与 `make demo` / `make render` 解耦：playwright 不主动起 vite preview
  // （与 screenshot.py 配合，由 Python 脚本启动 dev server + 截图）
  webServer: undefined,

  projects: [
    {
      name: 'chromium',
      use: {
        ...devices['Desktop Chrome'],
        viewport: { width: VIEWPORT_WIDTH, height: VIEWPORT_HEIGHT },
      },
    },
  ],
});
