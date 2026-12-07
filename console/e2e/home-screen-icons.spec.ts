import { test, expect, type Page } from "@playwright/test";

// The icons index.html advertises for the default Notifuse identity. iOS fills the transparency of a
// home screen icon with black and rounds its corners itself, so the icon must be opaque, with a
// white margin around the logo. The tab icons sit on a white tile, readable on a dark tab bar.

interface Pixels {
  width: number;
  height: number;
  data: number[];
}

const configJs = [
  'window.API_ENDPOINT = "https://localapi.notifuse.com:4000";',
  'window.VERSION = "45.0";',
  'window.ROOT_EMAIL = "";',
  "window.IS_INSTALLED = true;",
  "window.TIMEZONES = [];",
  "window.OIDC_ENABLED = false;",
  'window.OIDC_BUTTON_LABEL = "";',
].join("\n");

async function openConsole(page: Page) {
  await page.route("**/config.js*", (route) =>
    route.fulfill({
      status: 200,
      contentType: "application/javascript",
      body: configJs,
    }),
  );
  // Only the bootstrap matters here: React is never let through.
  await page.route("**/src/main.tsx*", () => {});
  await page.goto("/console/", { waitUntil: "commit" });
  await expect(page).toHaveTitle("Console | Notifuse");
}

function readPixels(page: Page, href: string): Promise<Pixels> {
  return page.evaluate(async (url) => {
    const blob = await (await fetch(url)).blob();
    const bitmap = await createImageBitmap(blob, {
      premultiplyAlpha: "none",
      colorSpaceConversion: "none",
    });
    const canvas = new OffscreenCanvas(bitmap.width, bitmap.height);
    const context = canvas.getContext("2d")!;
    context.drawImage(bitmap, 0, 0);
    const image = context.getImageData(0, 0, bitmap.width, bitmap.height);
    return {
      width: image.width,
      height: image.height,
      data: Array.from(image.data),
    };
  }, href);
}

const at = (p: Pixels, x: number, y: number) =>
  p.data.slice((y * p.width + x) * 4, (y * p.width + x) * 4 + 4);
const isWhite = ([r, g, b, a]: number[]) =>
  a === 255 && r >= 250 && g >= 250 && b >= 250;

function expectOpaqueWhiteWithMargin(p: Pixels, size: number) {
  expect([p.width, p.height]).toEqual([size, size]);
  const band = Math.floor((size * 12) / 100);
  let transparent = 0;
  let marginNotWhite = 0;
  let nonWhite = 0;
  let red = 0;
  for (let y = 0; y < size; y++) {
    for (let x = 0; x < size; x++) {
      const pixel = at(p, x, y);
      if (pixel[3] !== 255) transparent++;
      if (!isWhite(pixel)) nonWhite++;
      if (pixel[0] > 200 && pixel[1] < 80) red++;
      const inBand =
        x < band || y < band || x >= size - band || y >= size - band;
      if (inBand && !isWhite(pixel)) marginNotWhite++;
    }
  }
  expect(transparent, "transparent pixels").toBe(0);
  expect(marginNotWhite, "non-white pixels in the margin").toBe(0);
  expect(nonWhite, "the logo").toBeGreaterThan((size * size * 5) / 100);
  expect(red, "the logo dot").toBeGreaterThan(0);
}

test.describe("Home screen and tab icons", () => {
  test("the home screen icon is opaque white with a margin around the logo", async ({
    page,
  }) => {
    await openConsole(page);
    const link = page.locator('link[rel="apple-touch-icon"]');
    await expect(link).toHaveAttribute("sizes", "180x180");
    const href = await link.getAttribute("href");
    expectOpaqueWhiteWithMargin(await readPixels(page, href!), 180);
  });

  test("the tab icons sit on a white tile", async ({ page }) => {
    await openConsole(page);
    const links = page.locator('link[rel="icon"]');
    await expect(links).toHaveCount(2);
    for (const link of await links.all()) {
      const size = Number((await link.getAttribute("sizes"))!.split("x")[0]);
      const p = await readPixels(page, (await link.getAttribute("href"))!);
      expect([p.width, p.height]).toEqual([size, size]);
      const middle = Math.floor(size / 2);
      for (const [x, y] of [
        [middle, 0],
        [middle, size - 1],
        [0, middle],
        [size - 1, middle],
      ]) {
        expect(
          isWhite(at(p, x, y)),
          `edge pixel ${x},${y} of the ${size}px icon`,
        ).toBe(true);
      }
      expect(
        isWhite(at(p, middle, middle)),
        `centre of the ${size}px icon`,
      ).toBe(false);
    }
  });
});
