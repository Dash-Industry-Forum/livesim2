// Copyright 2026, DASH-Industry Forum. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE.md file.
//
// livesim2 C2PA demo: one live stream signed two ways, with C2PA Verifiable Segment Info
// (c2pa_vsi) and with per-segment manifests (c2pa_seg), each played in dash.js, which checks
// every segment. The page needs a dash.js build with C2PA validation in dashjs/ next to it,
// or at the http(s) URL given by ?dashjs=.
'use strict';

(() => {
  const params = new URLSearchParams(location.search);
  // httpURL resolves s against the page and returns it if it is an http(s) URL, else null.
  // A script URL from the query must not be a javascript: or data: URL.
  const httpURL = (s) => {
    try {
      const u = new URL(s, location.href);
      return u.protocol === 'http:' || u.protocol === 'https:' ? u.href : null;
    } catch (e) {
      return null;
    }
  };
  const assetParam = params.get('asset') || 'testpic_2s';
  // The asset goes into URL paths, so only plain path characters are accepted.
  const asset = /^[\w.-]+(\/[\w.-]+)*$/.test(assetParam) && !assetParam.split('/').includes('..') ?
    assetParam : 'testpic_2s';
  const dashjsURL = (params.get('dashjs') && httpURL(params.get('dashjs'))) || 'dashjs/dash.all.min.js';

  // URL path options of the per-segment player.
  const algs = [
    {key: 'ed25519', label: 'Ed25519', path: ''},
    {key: 'es256', label: 'ES256', path: 'c2paalg_es256/'},
    {key: 'ps256', label: 'PS256', path: 'c2paalg_ps256/'},
  ];
  // The ultra-low-latency preset makes a 2 s segment available once its first 30 fps frame is.
  const deliveries = [
    {key: 'whole', label: 'whole segments', path: ''},
    {key: 'll', label: 'low latency: 0.5 s chunks, 3 s target', path: 'chunkdur_0.5/ato_1.5/ltgt_3000/'},
    {key: 'ull', label: 'ultra-low latency: one frame per chunk, 1 s target',
      path: 'chunkdur_0.02/ato_1.96/ltgt_1000/'},
  ];
  const mediaTypes = ['video', 'audio'];
  const chipsPerTrack = 60;

  // C2PA boxes: a manifest store in a uuid box (livesim2 and c2pa-rs use the JUMBF UUID,
  // which dash.js accepts next to the C2PA manifest store UUID), and the VSI emsg.
  const c2paUUIDs = [
    [0xd8, 0xfe, 0xc3, 0xd6, 0x1b, 0x0e, 0x48, 0x3c, 0x92, 0x97, 0x58, 0x28, 0x87, 0x7e, 0xc4, 0x81],
    [0xd8, 0xfe, 0xc3, 0xd6, 0x1a, 0x96, 0x4f, 0x32, 0xa0, 0xf6, 0xf3, 0xec, 0xf9, 0x6c, 0x10, 0xea],
  ];
  const vsiScheme = 'urn:c2pa:verifiable-segment-info';

  const notice = (text) => {
    const el = document.getElementById('notice');
    el.textContent = (el.textContent ? el.textContent + ' ' : '') + text;
    el.hidden = false;
  };

  // emsgScheme returns the scheme_id_uri of the emsg box whose payload is data[start:end].
  function emsgScheme(data, start, end) {
    // Version 1 has timescale, presentation_time, event_duration and id before the strings.
    let p = start + 4 + (data[start] === 0 ? 0 : 4 + 8 + 4 + 4);
    let s = '';
    while (p < end && data[p] !== 0) {
      s += String.fromCharCode(data[p++]);
    }
    return s;
  }

  // c2paBytes returns the size of the top-level C2PA boxes in buffer.
  function c2paBytes(buffer) {
    const data = buffer instanceof Uint8Array ? buffer : new Uint8Array(buffer);
    const view = new DataView(data.buffer, data.byteOffset, data.byteLength);
    let pos = 0;
    let sum = 0;
    while (pos + 8 <= data.length) {
      let size = view.getUint32(pos);
      let header = 8;
      if (size === 1) {
        if (pos + 16 > data.length) {
          break;
        }
        size = Number(view.getBigUint64(pos + 8));
        header = 16;
      } else if (size === 0) {
        size = data.length - pos;
      }
      if (size < header || pos + size > data.length) {
        break;
      }
      const type = String.fromCharCode(data[pos + 4], data[pos + 5], data[pos + 6], data[pos + 7]);
      if (type === 'uuid' && size >= header + 16 &&
          c2paUUIDs.some((u) => u.every((b, i) => data[pos + header + i] === b))) {
        sum += size;
      } else if (type === 'emsg' && emsgScheme(data, pos + header, pos + size) === vsiScheme) {
        sum += size;
      }
      pos += size;
    }
    return sum;
  }

  // signMs returns the c2pa duration (ms) of a Server-Timing response header, or null.
  function signMs(headers) {
    if (!headers) {
      return null;
    }
    const name = Object.keys(headers).find((k) => k.toLowerCase() === 'server-timing');
    const m = name && /(?:^|,)\s*c2pa\s*;[^,]*\bdur=([\d.]+)/.exec(headers[name]);
    return m ? parseFloat(m[1]) : null;
  }

  const fmtBytes = (n) => `${Math.round(n).toLocaleString('en-US')} B`;
  const fmtMs = (n, digits) => (n === null ? '–' : `${n.toFixed(digits)} ms`);
  const avg = (sum, count) => (count ? sum / count : null);

  // A side is one player with its stream, statistics and segment grid.
  function makeSide(id, url) {
    const el = document.getElementById(id);
    const side = {el, url, video: el.querySelector('video'), player: null, gen: 0};
    side.grid = el.querySelector('.grid');
    side.rows = {};
    for (const mt of mediaTypes) {
      const row = document.createElement('div');
      row.className = 'track';
      row.innerHTML = `<span class="label">${mt}</span><span class="chips"></span>`;
      side.grid.appendChild(row);
      side.rows[mt] = row.querySelector('.chips');
    }
    return side;
  }

  function resetSide(side) {
    side.downloads = new Map(); // "mediaType/number" → what the response showed
    side.tracks = {};
    side.inits = {};
    side.issuer = '';
    for (const mt of mediaTypes) {
      side.tracks[mt] = {rep: '', checked: 0, valid: 0, missing: 0, c2pa: 0, total: 0, sized: 0,
        sign: 0, signed: 0, delay: 0, delayed: 0};
      side.rows[mt].textContent = '';
    }
    side.el.querySelector('.log').textContent = '';
    side.el.querySelector('.playing').hidden = true;
    render(side);
  }

  function log(side, text) {
    const el = side.el.querySelector('.log');
    el.textContent += `${new Date().toISOString().slice(11, 19)} ${text}\n`;
    el.scrollTop = el.scrollHeight;
  }

  // onResponse records the C2PA bytes and signing time of a segment response. In low-latency
  // mode, dash.js passes the chunks on as they arrive, and the response data holds only the
  // bytes after the last mdat, which is where a chunked segment's manifest box is.
  function onResponse(side, gen, resp) {
    if (gen !== side.gen) {
      return;
    }
    const req = resp.request && resp.request.customData && resp.request.customData.request;
    if (!req || !resp.data || typeof resp.data.byteLength !== 'number' ||
        (typeof resp.status === 'number' && (resp.status < 200 || resp.status > 299)) ||
        !mediaTypes.includes(req.mediaType)) {
      return;
    }
    const entry = {
      rep: req.representation ? req.representation.id : '',
      c2pa: c2paBytes(resp.data),
      total: resp.length > 0 ? resp.length : resp.data.byteLength,
      sign: signMs(resp.headers),
      at: performance.now(),
    };
    if (req.type === 'InitializationSegment') {
      side.inits[req.mediaType] = Object.assign(side.inits[req.mediaType] || {}, entry);
      render(side);
      return;
    }
    const m = /\/(\d+)\.m4s(?:$|\?)/.exec(resp.request.url || req.url || '');
    if (req.type === 'MediaSegment' && m) {
      side.downloads.set(`${req.mediaType}/${m[1]}`, entry);
      if (side.downloads.size > 200) {
        side.downloads.delete(side.downloads.keys().next().value);
      }
    }
  }

  function chipClass(status) {
    switch (status) {
      case 'valid': return 'valid';
      case 'invalid': return 'invalid';
      case 'missing': return 'missing';
      case 'unverified': return '';
      default: return 'warn'; // continuityInvalid, continuityUnsupported, replayed, reordered
    }
  }

  function addChip(side, mt, status, title) {
    const chips = side.rows[mt];
    const chip = document.createElement('span');
    chip.className = `chip ${chipClass(status)}`;
    chip.title = title;
    chips.appendChild(chip);
    while (chips.childElementCount > chipsPerTrack) {
      chips.firstElementChild.remove();
    }
  }

  function onValidated(side, gen, e) {
    if (gen !== side.gen || !mediaTypes.includes(e.mediaType)) {
      return;
    }
    const t = side.tracks[e.mediaType];
    if (e.status === 'missing') {
      const n = e.missingCount || 1;
      t.missing += n;
      addChip(side, e.mediaType, 'missing', `${n} segment(s) missing before the next one`);
      log(side, `${e.mediaType}: ${n} segment(s) missing`);
      render(side);
      return;
    }
    const key = `${e.mediaType}/${e.segmentNumber}`;
    const dl = side.downloads.get(key);
    side.downloads.delete(key);
    t.checked++;
    if (e.status === 'valid') {
      t.valid++;
    }
    const lines = [`#${e.segmentNumber} ${e.status}`];
    if (dl) {
      const delay = performance.now() - dl.at;
      t.rep = dl.rep;
      t.c2pa += dl.c2pa;
      t.total += dl.total;
      t.sized++;
      t.delay += delay;
      t.delayed++;
      if (dl.sign !== null) {
        t.sign += dl.sign;
        t.signed++;
      }
      lines.push(`representation ${dl.rep}`, `C2PA ${fmtBytes(dl.c2pa)} of ${fmtBytes(dl.total)}`,
        `signing ${fmtMs(dl.sign, 3)}`, `checked ${fmtMs(delay, 1)} after download`);
    }
    if (e.manifestId) {
      lines.push(`manifest ${e.manifestId}`);
    }
    if (e.previousManifestId) {
      lines.push(`previous ${e.previousManifestId}`);
    }
    if (e.issuer) {
      side.issuer = e.issuer;
      lines.push(`signer ${e.issuer}`);
    }
    if (e.errorCodes && e.errorCodes.length) {
      lines.push(e.errorCodes.join('\n'));
    }
    addChip(side, e.mediaType, e.status, lines.join('\n'));
    if (e.status !== 'valid') {
      log(side, `${e.mediaType} #${e.segmentNumber} ${e.status}: ${(e.errorCodes || []).join(', ')}`);
    }
    render(side);
  }

  function onInit(side, gen, e) {
    if (gen !== side.gen) {
      return;
    }
    const mt = e.mediaType || String(e.trackKey || '').split('/')[1];
    if (!mediaTypes.includes(mt)) {
      return;
    }
    side.inits[mt] = Object.assign(side.inits[mt] || {}, {valid: e.isValid, codes: e.errorCodes || []});
    if (e.issuer) {
      side.issuer = e.issuer;
    }
    if (!e.isValid) {
      log(side, `${mt} init invalid: ${(e.errorCodes || []).join(', ')}`);
    }
    render(side);
  }

  function render(side) {
    const rows = [['', 'valid', 'C2PA bytes', 'share', 'signing', 'checked after']];
    for (const mt of mediaTypes) {
      const init = side.inits[mt];
      if (init) {
        rows.push([`${mt} init ${init.rep || ''}`, init.valid === undefined ? '…' : (init.valid ? 'yes' : 'no'),
          init.c2pa ? fmtBytes(init.c2pa) : '–',
          init.total ? `${(100 * init.c2pa / init.total).toFixed(1)} %` : '–',
          init.sign !== null && init.sign !== undefined ? fmtMs(init.sign, 2) : 'at startup', '']);
      }
    }
    for (const mt of mediaTypes) {
      const t = side.tracks[mt];
      if (!t.checked && !t.missing) {
        continue;
      }
      rows.push([`${mt} ${t.rep}`, `${t.valid} of ${t.checked}` + (t.missing ? `, ${t.missing} missing` : ''),
        t.sized ? fmtBytes(t.c2pa / t.sized) : '–',
        t.total ? `${(100 * t.c2pa / t.total).toFixed(1)} %` : '–',
        fmtMs(avg(t.sign, t.signed), 2), fmtMs(avg(t.delay, t.delayed), 1)]);
    }
    const table = side.el.querySelector('table.stats');
    table.textContent = '';
    rows.forEach((cells, i) => {
      const tr = (i === 0 ? table.createTHead() : table.tBodies[0] || table.createTBody()).insertRow();
      cells.forEach((c) => {
        const cell = document.createElement(i === 0 ? 'th' : 'td');
        cell.textContent = c;
        tr.appendChild(cell);
      });
    });
  }

  function start(side) {
    if (side.player) {
      side.player.reset();
    }
    const gen = ++side.gen;
    resetSide(side);
    const url = side.url();
    side.el.querySelector('a.mpd').href = url;
    const player = dashjs.MediaPlayer().create();
    player.updateSettings({streaming: {c2pa: {enabled: true, method: 'auto'}}});
    player.addResponseInterceptor((resp) => {
      try {
        onResponse(side, gen, resp);
      } catch (err) {
        console.warn('c2pa demo: response', err);
      }
      return Promise.resolve(resp);
    });
    const ev = dashjs.MediaPlayer.events;
    player.on(ev.C2PA_SEGMENT_VALIDATED, (e) => onValidated(side, gen, e));
    player.on(ev.C2PA_INIT_PROCESSED, (e) => onInit(side, gen, e));
    player.on(ev.C2PA_ERROR, (e) => log(side, `C2PA error ${e.errorCode || ''} ${e.message || ''}`));
    player.on(ev.ERROR, (e) => log(side, `player error ${e.error ? `${e.error.code} ${e.error.message}` : ''}`));
    player.initialize(side.video, url, true);
    side.player = player;
    document.getElementById('playerVersion').textContent = player.getVersion();
  }

  // Shows the live latency and the signer in an overlay on each video.
  function tick(sides) {
    for (const side of sides) {
      if (!side.player || !side.player.isReady()) {
        continue;
      }
      const latency = side.player.getCurrentLiveLatency();
      const overlay = side.el.querySelector('.playing');
      overlay.querySelector('.latency').textContent = latency > 0 ? `latency ${latency.toFixed(2)} s` : '';
      overlay.querySelector('.signer').textContent = side.issuer ? `signer ${side.issuer}` : '';
      overlay.hidden = !(latency > 0) && !side.issuer;
    }
  }

  function fillSelect(select, options, selected) {
    for (const o of options) {
      select.add(new Option(o.label, o.key, false, o.key === selected));
    }
  }

  function loadScript(src) {
    return new Promise((resolve, reject) => {
      const s = document.createElement('script');
      s.src = src;
      s.onload = resolve;
      s.onerror = () => reject(new Error(`cannot load ${src}`));
      document.head.appendChild(s);
    });
  }

  async function main() {
    document.getElementById('asset').textContent = asset;
    try {
      await loadScript(dashjsURL);
    } catch (e) {
      notice(`The page needs a dash.js build with C2PA validation at ${dashjsURL}. ` +
        'See "C2PA demo page" in the livesim2 README.');
      return;
    }
    if (typeof dashjs === 'undefined' || !dashjs.MediaPlayer.events.C2PA_SEGMENT_VALIDATED) {
      notice(`The dash.js at ${dashjsURL} has no C2PA validation.`);
      return;
    }

    const segEl = document.getElementById('seg');
    const algSelect = segEl.querySelector('select.alg');
    const deliverySelect = segEl.querySelector('select.delivery');
    fillSelect(algSelect, algs, params.get('alg') || 'ed25519');
    fillSelect(deliverySelect, deliveries, params.get('delivery') || 'whole');
    const pathOf = (options, key) => (options.find((o) => o.key === key) || options[0]).path;

    // utc_httpisoms gives the players the time from time.akamai.com in milliseconds. livesim2
    // makes segments available by its own clock, so that must be synchronized too. utc_head
    // would give them livesim2's time, but only in whole seconds, which makes the reported
    // latency up to 1 s too low.
    const vsi = makeSide('vsi', () => `/livesim2/c2pa_vsi/utc_httpisoms/${asset}/Manifest.mpd`);
    const seg = makeSide('seg', () => '/livesim2/c2pa_seg/' + pathOf(algs, algSelect.value) +
      pathOf(deliveries, deliverySelect.value) + `utc_httpisoms/${asset}/Manifest.mpd`);
    const restartSeg = () => {
      const q = new URLSearchParams(location.search);
      q.set('alg', algSelect.value);
      q.set('delivery', deliverySelect.value);
      history.replaceState(null, '', `?${q}`);
      start(seg);
    };
    algSelect.addEventListener('change', restartSeg);
    deliverySelect.addEventListener('change', restartSeg);

    start(vsi);
    start(seg);
    setInterval(() => tick([vsi, seg]), 1000);
  }

  main();
})();
