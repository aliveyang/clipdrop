// Minimal zero-dependency ISO/IEC 18004 QR Code SVG generator (Byte mode, ECC-L, Version 1..10).
// Supports UTF-8 URLs up to 271 bytes (ClipDrop pairing URLs are ~100-130 bytes).

const GF_EXP = new Uint8Array(512);
const GF_LOG = new Uint8Array(256);
(() => {
  let x = 1;
  for (let i = 0; i < 255; i++) {
    GF_EXP[i] = x;
    GF_LOG[x] = i;
    x <<= 1;
    if (x & 0x100) x ^= 0x11d;
  }
  for (let i = 255; i < 512; i++) GF_EXP[i] = GF_EXP[i - 255];
})();

function gfMul(a, b) {
  if (a === 0 || b === 0) return 0;
  return GF_EXP[GF_LOG[a] + GF_LOG[b]];
}

function rsGeneratorPoly(degree) {
  let poly = [1];
  for (let i = 0; i < degree; i++) {
    const next = new Array(poly.length + 1).fill(0);
    const factor = GF_EXP[i];
    for (let j = 0; j < poly.length; j++) {
      next[j] ^= poly[j];
      next[j + 1] ^= gfMul(poly[j], factor);
    }
    poly = next;
  }
  return poly;
}

function rsRemainder(data, ecLen) {
  const gen = rsGeneratorPoly(ecLen);
  const res = new Uint8Array(ecLen);
  for (let i = 0; i < data.length; i++) {
    const factor = data[i] ^ res[0];
    res.copyWithin(0, 1);
    res[ecLen - 1] = 0;
    for (let j = 0; j < ecLen; j++) {
      res[j] ^= gfMul(gen[j + 1], factor);
    }
  }
  return res;
}

// [version, ecPerBlock, blocks(array of data codewords per block), alignCoords]
const VERSIONS = [
  null,
  { v: 1, ec: 7, blocks: [19], align: [] },
  { v: 2, ec: 10, blocks: [34], align: [6, 18] },
  { v: 3, ec: 15, blocks: [55], align: [6, 22] },
  { v: 4, ec: 20, blocks: [80], align: [6, 26] },
  { v: 5, ec: 26, blocks: [108], align: [6, 30] },
  { v: 6, ec: 18, blocks: [68, 68], align: [6, 34] },
  { v: 7, ec: 20, blocks: [78, 78], align: [6, 22, 38] },
  { v: 8, ec: 24, blocks: [97, 97], align: [6, 24, 42] },
  { v: 9, ec: 30, blocks: [116, 116], align: [6, 26, 46] },
  { v: 10, ec: 18, blocks: [68, 68, 69, 69], align: [6, 28, 50] }
];

function bchFormatInfo(mask) {
  // ECC-L = 01 (binary) -> 01 << 3 | mask
  const data = (0b01 << 3) | mask;
  let rem = data << 10;
  for (let i = 14; i >= 10; i--) {
    if ((rem >> i) & 1) rem ^= 0x537 << (i - 10);
  }
  return ((data << 10) | rem) ^ 0x5412;
}

function bchVersionInfo(ver) {
  let rem = ver << 12;
  for (let i = 17; i >= 12; i--) {
    if ((rem >> i) & 1) rem ^= 0x1f25 << (i - 12);
  }
  return (ver << 12) | rem;
}

export function generateQrMatrix(text) {
  const bytes = new TextEncoder().encode(text);
  let spec = null;
  for (let v = 1; v < VERSIONS.length; v++) {
    const s = VERSIONS[v];
    const capBytes = s.blocks.reduce((a, b) => a + b, 0);
    const lenBits = v <= 9 ? 8 : 16;
    if (4 + lenBits + bytes.length * 8 <= capBytes * 8) {
      spec = s;
      break;
    }
  }
  if (!spec) throw new Error("QR payload too long");

  const capBytes = spec.blocks.reduce((a, b) => a + b, 0);
  const bits = [];
  const pushBits = (val, n) => {
    for (let i = n - 1; i >= 0; i--) bits.push((val >> i) & 1);
  };
  pushBits(0b0100, 4); // Byte mode
  pushBits(bytes.length, spec.v <= 9 ? 8 : 16);
  for (const b of bytes) pushBits(b, 8);
  const maxBits = capBytes * 8;
  for (let i = 0; i < 4 && bits.length < maxBits; i++) bits.push(0);
  while (bits.length % 8 !== 0) bits.push(0);
  const padBytes = [0xec, 0x11];
  let pi = 0;
  while (bits.length < maxBits) {
    pushBits(padBytes[pi++ & 1], 8);
  }

  const dataBytes = new Uint8Array(capBytes);
  for (let i = 0; i < capBytes; i++) {
    let v = 0;
    for (let j = 0; j < 8; j++) v = (v << 1) | bits[i * 8 + j];
    dataBytes[i] = v;
  }

  // Split into RS blocks and interleave
  const dataBlocks = [];
  const ecBlocks = [];
  let offset = 0;
  for (const blen of spec.blocks) {
    const blk = dataBytes.subarray(offset, offset + blen);
    offset += blen;
    dataBlocks.push(blk);
    ecBlocks.push(rsRemainder(blk, spec.ec));
  }

  const finalBytes = [];
  const maxDataLen = Math.max(...spec.blocks);
  for (let i = 0; i < maxDataLen; i++) {
    for (const blk of dataBlocks) {
      if (i < blk.length) finalBytes.push(blk[i]);
    }
  }
  for (let i = 0; i < spec.ec; i++) {
    for (const ec of ecBlocks) finalBytes.push(ec[i]);
  }

  const size = spec.v * 4 + 17;
  const grid = Array.from({ length: size }, () => new Uint8Array(size));
  const reserved = Array.from({ length: size }, () => new Uint8Array(size));

  const setFunc = (r, c, val) => {
    if (r < 0 || r >= size || c < 0 || c >= size) return;
    grid[r][c] = val ? 1 : 0;
    reserved[r][c] = 1;
  };

  const drawFinder = (r0, c0) => {
    for (let r = -1; r <= 7; r++) {
      for (let c = -1; c <= 7; c++) {
        const rr = r0 + r;
        const cc = c0 + c;
        if (rr < 0 || rr >= size || cc < 0 || cc >= size) continue;
        const on =
          r >= 0 && r <= 6 && c >= 0 && c <= 6 &&
          (r === 0 || r === 6 || c === 0 || c === 6 || (r >= 2 && r <= 4 && c >= 2 && c <= 4));
        setFunc(rr, cc, on);
      }
    }
  };
  drawFinder(0, 0);
  drawFinder(0, size - 7);
  drawFinder(size - 7, 0);

  // Timing patterns
  for (let i = 8; i < size - 8; i++) {
    setFunc(6, i, i % 2 === 0);
    setFunc(i, 6, i % 2 === 0);
  }

  // Alignment patterns (skip only the 3 corners occupied by finder patterns, NOT timing patterns)
  for (const r of spec.align) {
    for (const c of spec.align) {
      const inTopLeft = r <= 8 && c <= 8;
      const inTopRight = r <= 8 && c >= size - 8;
      const inBottomLeft = r >= size - 8 && c <= 8;
      if (inTopLeft || inTopRight || inBottomLeft) continue;
      for (let dr = -2; dr <= 2; dr++) {
        for (let dc = -2; dc <= 2; dc++) {
          const on = Math.max(Math.abs(dr), Math.abs(dc)) !== 1;
          setFunc(r + dr, c + dc, on);
        }
      }
    }
  }

  // Reserve format info + dark module
  for (let i = 0; i < 9; i++) {
    if (i !== 6) {
      setFunc(8, i, 0);
      setFunc(i, 8, 0);
    }
  }
  for (let i = 0; i < 8; i++) {
    setFunc(8, size - 1 - i, 0);
    setFunc(size - 1 - i, 8, 0);
  }
  setFunc(size - 8, 8, 1);

  // Version info for v >= 7
  if (spec.v >= 7) {
    const vbits = bchVersionInfo(spec.v);
    for (let i = 0; i < 18; i++) {
      const bit = (vbits >> i) & 1;
      const a = Math.floor(i / 3);
      const b = size - 11 + (i % 3);
      setFunc(a, b, bit);
      setFunc(b, a, bit);
    }
  }

  // Place data bits with mask 0: (r + c) % 2 === 0
  const mask = 0;
  let bitIdx = 0;
  const totalBits = finalBytes.length * 8;
  for (let col = size - 1; col >= 1; col -= 2) {
    if (col === 6) col--;
    const upward = (((size - 1 - col) >> 1) & 1) === 0;
    for (let i = 0; i < size; i++) {
      const row = upward ? size - 1 - i : i;
      for (let dc = 0; dc < 2; dc++) {
        const c = col - dc;
        if (reserved[row][c]) continue;
        let bit = 0;
        if (bitIdx < totalBits) {
          bit = (finalBytes[bitIdx >> 3] >> (7 - (bitIdx & 7))) & 1;
          bitIdx++;
        }
        if ((row + c) % 2 === 0) bit ^= 1;
        grid[row][c] = bit;
      }
    }
  }

  // Write format info
  const fbits = bchFormatInfo(mask);
  for (let i = 0; i <= 5; i++) grid[8][i] = (fbits >> (14 - i)) & 1;
  grid[8][7] = (fbits >> 8) & 1;
  grid[8][8] = (fbits >> 7) & 1;
  grid[7][8] = (fbits >> 6) & 1;
  for (let i = 9; i < 15; i++) grid[14 - i][8] = (fbits >> (14 - i)) & 1;
  for (let i = 0; i < 7; i++) grid[size - 1 - i][8] = (fbits >> (14 - i)) & 1;
  for (let i = 7; i < 15; i++) grid[8][size - 15 + i] = (fbits >> (14 - i)) & 1;

  return grid;
}

export function renderQrSvg(text) {
  const matrix = generateQrMatrix(text);
  const n = matrix.length;
  const quiet = 4;
  const dim = n + quiet * 2;
  let paths = "";
  for (let r = 0; r < n; r++) {
    for (let c = 0; c < n; c++) {
      if (matrix[r][c]) {
        paths += `M${c + quiet},${r + quiet}h1v1h-1z`;
      }
    }
  }
  return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 ${dim} ${dim}" shape-rendering="crispEdges"><rect width="${dim}" height="${dim}" fill="#ffffff"/><path d="${paths}" fill="#0f172a"/></svg>`;
}
