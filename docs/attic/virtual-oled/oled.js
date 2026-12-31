  // in state
    oledBytes: null,
    oledPhosphor: "cyan",

  const PHOSPHORS = {
    cyan:  [48, 226, 255],
    white: [232, 242, 255],
    amber: [255, 196, 62],
  };

  // ==================== VIRTUAL OLED MIRROR ====================
  function decodeBase64Bytes(b64) {
    const bin = atob(b64);
    const out = new Uint8Array(bin.length);
    for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
    return out;
  }

  function drawOLED(bytes) {
    if (!bytes || bytes.length < 1024) return;
    state.oledBytes = bytes;
    const canvas = $("oled-canvas");
    const ctx = canvas.getContext("2d");
    const img = ctx.createImageData(128, 64);
    const data = img.data;
    const [r, g, b] = PHOSPHORS[state.oledPhosphor] || PHOSPHORS.cyan;

    // SSD1306/SH1106 native page layout: 8 pages x 128 columns, bit 0 = top pixel
    for (let page = 0; page < 8; page++) {
      const pageBase = page * 128;
      const yBase = page * 8;
      for (let x = 0; x < 128; x++) {
        const col = bytes[pageBase + x];
        for (let bit = 0; bit < 8; bit++) {
          const on = (col & (1 << bit)) !== 0;
          const idx = ((yBase + bit) * 128 + x) * 4;
          if (on) {
            data[idx] = r;
            data[idx + 1] = g;
            data[idx + 2] = b;
            data[idx + 3] = 255;
          } else {
            data[idx] = 2;
            data[idx + 1] = 5;
            data[idx + 2] = 10;
            data[idx + 3] = 255;
          }
        }
      }
    }
    ctx.putImageData(img, 0, 0);
  }

  function initOLEDControls() {
    const canvas = $("oled-canvas");
    const bezel = $("oled-bezel");
    document.querySelectorAll("[data-oled-scale]").forEach((btn) => {
      btn.addEventListener("click", () => {
        document.querySelectorAll("[data-oled-scale]").forEach((b) => b.classList.remove("active"));
        btn.classList.add("active");
        canvas.classList.toggle("scale-2", btn.dataset.oledScale === "2");
        canvas.classList.toggle("scale-3", btn.dataset.oledScale === "3");
      });
    });
    $("oled-phosphor").addEventListener("change", (e) => {
      state.oledPhosphor = e.target.value;
      bezel.dataset.phosphor = state.oledPhosphor;
      if (state.oledBytes) drawOLED(state.oledBytes);
    });
  }

  async function refreshOLED() {
    if (isHome) return;
    try {
      const o = await apiJSON("/api/oled");
      if (o && o.framebuffer) drawOLED(decodeBase64Bytes(o.framebuffer));
    } catch (_) {}
  }

  // in connectSSE()
    es.addEventListener("oled", (e) => {
      try {
        const payload = JSON.parse(e.data);
        if (payload && payload.framebuffer) {
          drawOLED(decodeBase64Bytes(payload.framebuffer));
        }
      } catch (_) {}
    });

  // in renderHeader()
    const oledName = sys.oled_type === 6 ? '128×64 SH1106 1.3"' : '128×64 SSD1306 0.96"';
    $("oled-model").textContent = sys.oled_enabled === false ? `${oledName} (virtual)` : oledName;

  // when the page has loaded
    initOLEDControls();
    refreshOLED();
