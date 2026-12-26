// Pixel comparison in the browser, so no image library is needed.
// TOLERANCE is the largest per-channel difference (of 255) accepted as text smoothing.
// Do not raise it to make a frame pass.
import { readFileSync, writeFileSync } from "node:fs";

export const TOLERANCE = 2;

export async function compare(browser, aPath, bPath, diffPath) {
  const page = await browser.newPage();
  const uri = (p) => `data:image/png;base64,${readFileSync(p).toString("base64")}`;
  const result = await page.evaluate(
    async ([a, b, tolerance]) => {
      const load = async (src) => {
        const img = new Image();
        img.src = src;
        await img.decode();
        return img;
      };
      const [x, y] = [await load(a), await load(b)];
      const width = Math.max(x.width, y.width);
      const height = Math.max(x.height, y.height);
      const canvas = document.createElement("canvas");
      canvas.width = width;
      canvas.height = height;
      const ctx = canvas.getContext("2d", { willReadFrequently: true });
      const pixels = (img) => {
        ctx.clearRect(0, 0, width, height);
        ctx.drawImage(img, 0, 0);
        return ctx.getImageData(0, 0, width, height).data;
      };
      const p = pixels(x);
      const q = pixels(y);
      const out = ctx.createImageData(width, height);
      let exact = 0;
      let over = 0;
      for (let i = 0; i < p.length; i += 4) {
        const d = Math.max(Math.abs(p[i] - q[i]), Math.abs(p[i + 1] - q[i + 1]), Math.abs(p[i + 2] - q[i + 2]), Math.abs(p[i + 3] - q[i + 3]));
        if (d > 0) exact++;
        if (d > tolerance) over++;
        const grey = (p[i] + p[i + 1] + p[i + 2]) / 9;
        out.data.set(d > tolerance ? [255, 0, 0, 255] : [grey, grey, grey, 255], i);
      }
      ctx.putImageData(out, 0, 0);
      const total = width * height;
      return {
        sameSize: x.width === y.width && x.height === y.height,
        pixels: total,
        tolerance,
        differingExact: exact,
        differingOverTolerance: over,
        equalPercent: Math.floor((1 - over / total) * 1e6) / 1e4,
        equalPercentExact: Math.floor((1 - exact / total) * 1e6) / 1e4,
        diff: canvas.toDataURL(),
      };
    },
    [uri(aPath), uri(bPath), TOLERANCE],
  );
  await page.close();
  writeFileSync(diffPath, Buffer.from(result.diff.split(",")[1], "base64"));
  delete result.diff;
  return result;
}
