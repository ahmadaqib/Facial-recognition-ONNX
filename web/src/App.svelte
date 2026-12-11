<script>
  import { onMount } from 'svelte'

  let cfg = $state(null)
  let employees = $state([])
  let empId = $state('')
  let newName = $state('')
  let label = $state('genuine')
  let busy = $state(false)
  let step = $state('')
  let result = $state(null)
  let resultHttp = $state(0)
  let stats = $state(null)
  let logs = $state([])
  let lowLight = $state(false)
  let luma = $state(0)
  let camError = $state('')
  let video
  const deviceId = getDeviceId()

  function getDeviceId() {
    try {
      let id = localStorage.getItem('device_id')
      if (!id) localStorage.setItem('device_id', (id = crypto.randomUUID()))
      return id
    } catch { return crypto.randomUUID() }
  }

  // API_TOKEN on the server -> ask once, keep it in this browser
  function token() {
    try { return localStorage.getItem('api_token') || '' } catch { return '' }
  }
  async function api(path, opts = {}, retried = false) {
    const headers = { ...(opts.headers || {}) }
    if (token()) headers.Authorization = 'Bearer ' + token()
    const r = await fetch('/api/v1' + path, { ...opts, headers })
    if (r.status === 401 && !retried) {
      const t = prompt('API token:')
      if (t) {
        try { localStorage.setItem('api_token', t) } catch {}
        return api(path, opts, true)
      }
    }
    const body = r.status === 204 ? null : await r.json().catch(() => null)
    return { status: r.status, body }
  }
  const json = (method, body) => ({ method, headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) })

  async function refresh() {
    employees = (await api('/employees')).body ?? []
    if (!empId && employees.length) empId = employees[0].id
    stats = (await api('/stats')).body
    logs = (await api('/logs?limit=50')).body ?? []
  }

  async function addEmployee() {
    if (!newName.trim()) return
    const r = await api('/employees', json('POST', { name: newName.trim() }))
    if (r.status === 201) { empId = r.body.id; newName = '' }
    await refresh()
  }

  async function registerKiosk() {
    const loc = prompt('Nama lokasi kiosk:', 'Lobi')
    if (loc) await api('/kiosks', json('POST', { device_id: deviceId, location_name: loc }))
  }

  onMount(async () => {
    cfg = (await api('/config')).body
    await refresh()
    try {
      const stream = await navigator.mediaDevices.getUserMedia({
        video: { facingMode: 'user', width: { ideal: 640 }, height: { ideal: 480 } }, audio: false,
      })
      video.srcObject = stream
      await video.play()
    } catch (e) {
      camError = 'Kamera tidak bisa dibuka: ' + e.message + ' (butuh HTTPS atau localhost)'
    }
    // Low-light UI assist (spec §2.2): mean Rec.601 luminance of the preview every 500 ms
    const c = document.createElement('canvas')
    c.width = 64; c.height = 48
    const ctx = c.getContext('2d', { willReadFrequently: true })
    const t = setInterval(() => {
      if (!video?.videoWidth) return
      ctx.drawImage(video, 0, 0, 64, 48)
      const d = ctx.getImageData(0, 0, 64, 48).data
      let s = 0
      for (let i = 0; i < d.length; i += 4) s += 0.299 * d[i] + 0.587 * d[i + 1] + 0.114 * d[i + 2]
      luma = s / (64 * 48)
      lowLight = luma < 45
    }, 500)
    return () => clearInterval(t)
  })

  // frame <=640 px per side (server rejects larger), JPEG
  function grab() {
    const s = Math.min(1, 640 / Math.max(video.videoWidth, video.videoHeight))
    const c = document.createElement('canvas')
    c.width = Math.round(video.videoWidth * s)
    c.height = Math.round(video.videoHeight * s)
    c.getContext('2d').drawImage(video, 0, 0, c.width, c.height)
    return new Promise((res) => c.toBlob(res, 'image/jpeg', 0.92))
  }

  function gps() {
    return new Promise((res, rej) => {
      if (!navigator.geolocation) return rej(new Error('Geolocation tidak tersedia'))
      navigator.geolocation.getCurrentPosition(
        (p) => res({ lat: p.coords.latitude, lng: p.coords.longitude, accuracy_m: p.coords.accuracy }),
        (e) => rej(new Error('GPS gagal: ' + e.message)),
        { enableHighAccuracy: true, timeout: 10000, maximumAge: 0 })
    })
  }

  const sleep = (ms) => new Promise((r) => setTimeout(r, ms))

  async function run(purpose) {
    if (!empId || busy || !video?.videoWidth) return
    busy = true; result = null; resultHttp = 0
    try {
      // 1) GPS first (spec §2.1), then challenge so GPS time doesn't eat the TTL
      let loc = {}
      if (purpose !== 'ENROLL') {
        step = 'Mengunci GPS…'
        loc = await gps()
      }
      step = 'Membuat challenge…'
      const ch = await api('/face/challenges', json('POST', { employee_id: empId, purpose, ...loc }))
      if (ch.status !== 201) { result = ch.body; resultHttp = ch.status; return }

      // 2) two frames 150–400 ms apart
      step = 'Mengambil frame…'
      const t0 = performance.now()
      const prev = await grab()
      await sleep(250)
      const main = await grab()
      const gap = Math.round(performance.now() - t0)

      // 3) verify; network/5xx/429 retries reuse the same Idempotency-Key (spec §2.3)
      const key = crypto.randomUUID()
      for (let attempt = 0; attempt < 3; attempt++) {
        step = attempt ? `Retry ${attempt}…` : 'Verifikasi…'
        const fd = new FormData()
        fd.append('employee_id', empId)
        fd.append('challenge_id', ch.body.challenge_id)
        fd.append('frame_gap_ms', gap)
        if (label !== 'none') fd.append('label', label)
        fd.append('frame_prev', prev, 'prev.jpg')
        fd.append('frame_main', main, 'main.jpg')
        try {
          const r = await api('/face/verify', { method: 'POST', body: fd, headers: { 'Idempotency-Key': key, 'X-Device-Id': deviceId } })
          if (r.status === 429 || r.status >= 500) { await sleep(1000 * (attempt + 1)); continue }
          result = r.body; resultHttp = r.status
          break
        } catch { await sleep(1000 * (attempt + 1)) }
      }
    } catch (e) {
      result = { error: e.message }
    } finally {
      busy = false; step = ''
      await refresh()
    }
  }

  async function setLabel(id, value) {
    await api('/logs/' + id, json('PATCH', { label: value || null }))
    await refresh()
  }

  // [name, metrics key, ok(value, thresholds), threshold text]
  const GATES = [
    ['Face IoU', 'face_iou', (v, t) => v >= t.FACE_IOU_MIN, (t) => `≥ ${t.FACE_IOU_MIN}`],
    ['MAD wajah', 'mad_face', (v, t) => v >= t.MAD_FACE_MIN && v <= t.MAD_FACE_MAX, (t) => `${t.MAD_FACE_MIN} – ${t.MAD_FACE_MAX}`],
    ['Geser landmark (px)', 'landmark_shift_px', (v, t) => v >= t.LM_SHIFT_MIN_PX, (t) => `≥ ${t.LM_SHIFT_MIN_PX}`],
    ['Blur', 'blur', (v, t) => v >= t.BLUR_MIN, (t) => `≥ ${t.BLUR_MIN}`],
    ['Luminance rata-rata', 'luma_mean', (v, t) => v >= t.LUMA_MIN && v <= t.LUMA_MAX, (t) => `${t.LUMA_MIN} – ${t.LUMA_MAX}`],
    ['Kontras σ', 'luma_std', (v, t) => v >= t.LUMA_STD_MIN, (t) => `≥ ${t.LUMA_STD_MIN}`],
    ['Glare', 'glare_ratio', (v, t) => v <= t.GLARE_RATIO_MAX, (t) => `≤ ${t.GLARE_RATIO_MAX}`],
    ['Asimetri kiri-kanan', 'lr_asymmetry', (v, t) => v <= t.LR_ASYM_MAX, (t) => `≤ ${t.LR_ASYM_MAX}`],
    ['Liveness', 'liveness', (v, t) => v >= t.LIVENESS_MIN, (t) => `≥ ${t.LIVENESS_MIN}`],
  ]
  // spec.md §6: user-facing message per code (403s are generic unless DEBUG_RESPONSE=1)
  const MSG = {
    ENROLLED: 'Wajah terdaftar', VERIFIED: 'Absen berhasil',
    NOT_ENROLLED: 'Belum ada wajah terdaftar: lakukan Enroll dulu',
    UNSTABLE_CAPTURE: 'Tahan HP tetap stabil', BLURRY_IMAGE: 'Gambar buram, bersihkan kamera',
    POOR_LIGHTING: 'Cari tempat lebih terang', GLARE_DETECTED: 'Hindari pantulan cahaya / kacamata',
    UNEVEN_LIGHTING: 'Hadapkan wajah ke sumber cahaya', NO_FACE: 'Wajah tidak terdeteksi',
    MULTIPLE_FACES: 'Pastikan hanya satu wajah di kamera', SPOOF_REJECTED: 'Liveness rendah (terdeteksi seperti layar/foto)',
    STATIC_FEED_DETECTED: 'Frame statis terdeteksi', FACE_MISMATCH: 'Wajah tidak cocok', REPLAY_DETECTED: 'Frame sama dikirim ulang',
    VERIFICATION_FAILED: 'Verifikasi gagal', CHALLENGE_EXPIRED_OR_USED: 'Waktu habis, coba lagi',
    ENROLL_LIMIT: 'Sudah 3 enroll (maksimal)', DUPLICATE_FACE: 'Wajah ini sudah terdaftar di karyawan lain',
    GPS_REQUIRED: 'Izinkan akses lokasi', BUSY: 'Server sibuk, coba lagi', UNAUTHORIZED: 'Token API salah',
  }
  const selected = $derived(employees.find((e) => e.id === empId))
  const enrolled = $derived((selected?.anchors ?? 0) > 0)
  const fmt = (v, d = 3) => (v === null || v === undefined ? '–' : Number(v).toFixed(d))
  const pct = (v) => (v * 100).toFixed(1) + '%'
</script>

<main>
  <header>
    <h1>Uji Akurasi Absensi Wajah</h1>
    {#if cfg}
      <span class="badge" class:warn={cfg.log_only}>{cfg.log_only ? 'LOG-ONLY (kalibrasi)' : 'ENFORCE'}</span>
      {#if !cfg.debug}<span class="badge warn">DEBUG_RESPONSE=0 → skor tidak tampil</span>{/if}
    {/if}
  </header>

  <section class="grid">
    <div>
      <div class="cam" class:ring={lowLight}>
        <!-- svelte-ignore a11y_media_has_caption -->
        <video bind:this={video} playsinline muted></video>
      </div>
      {#if camError}<p class="err">{camError}</p>{/if}
      <p class="muted">Luminance preview: {luma.toFixed(0)} {lowLight ? '(ring cahaya aktif)' : ''}</p>
    </div>

    <div class="panel">
      <label>Karyawan
        <select bind:value={empId}>
          {#each employees as e (e.id)}
            <option value={e.id}>{e.name} — {e.anchors} anchor{e.has_rolling ? ' + rolling' : ''}{e.requires_post_audit ? ' · perlu audit' : ''}</option>
          {/each}
        </select>
      </label>
      <div class="row">
        <input placeholder="Nama karyawan baru" bind:value={newName} onkeydown={(e) => e.key === 'Enter' && addEmployee()} />
        <button onclick={addEmployee}>Tambah</button>
      </div>

      <fieldset>
        <legend>Label percobaan (untuk kalibrasi)</legend>
        <label><input type="radio" bind:group={label} value="genuine" /> Asli</label>
        <label><input type="radio" bind:group={label} value="spoof" /> Spoof (layar/foto/replay)</label>
        <label><input type="radio" bind:group={label} value="none" /> Tanpa label</label>
      </fieldset>

      <div class="row">
        <button disabled={busy || !empId} onclick={() => run('ENROLL')}>Enroll</button>
        <button class="primary" disabled={busy || !empId || !enrolled} onclick={() => run('CHECK_IN')}>Check-in</button>
        <button disabled={busy || !empId || !enrolled} onclick={() => run('CHECK_OUT')}>Check-out</button>
      </div>
      {#if empId && !enrolled}<p class="muted">Check-in aktif setelah Enroll berhasil minimal 1×.</p>{/if}
      {#if step}<p class="muted">{step}</p>{/if}

      {#if result}
        <div class="result" class:ok={resultHttp === 200} class:bad={resultHttp !== 200}>
          <strong>{MSG[result.status ?? result.error] ?? (result.status ?? result.error)}</strong>
          <div class="muted">{resultHttp || ''} {result.status ?? result.error}</div>
          {#if result.would_reject}<div>Log-only: akan ditolak <b>{result.would_reject.code}</b></div>{/if}
          {#if result.gate && resultHttp !== 200}<div>Gate: <b>{result.gate.code}</b></div>{/if}
          {#if result.similarity !== undefined}<div>Similarity: {fmt(result.similarity)} (min {cfg?.thresholds.SIMILARITY_MIN})</div>{/if}
          {#if result.replay_max !== undefined}<div>Replay max: {fmt(result.replay_max, 4)} · anchor max: {fmt(result.anchor_max)}</div>{/if}
          {#if result.challenge_created_at}
            <div class="muted">challenge: {new Date(result.challenge_created_at).toLocaleTimeString()} · verified: {new Date(result.verified_at).toLocaleTimeString()}</div>
          {/if}
        </div>
        {#if result.metrics && cfg}
          <table>
            <thead><tr><th>Metrik</th><th>Nilai</th><th>Threshold</th><th></th></tr></thead>
            <tbody>
              {#each GATES as [name, k, ok, txt]}
                <tr><td>{name}</td><td>{fmt(result.metrics[k])}</td><td>{txt(cfg.thresholds)}</td>
                  <td>{ok(result.metrics[k], cfg.thresholds) ? '✅' : '❌'}</td></tr>
              {/each}
            </tbody>
          </table>
        {/if}
      {/if}

      <p class="muted small">Device ID: {deviceId.slice(0, 8)}… <button class="link" onclick={registerKiosk}>daftarkan sebagai kiosk</button></p>
    </div>
  </section>

  {#if stats}
    <section class="stats">
      {#each ['genuine', 'spoof'] as k}
        <div class="stat">
          <h3>{k === 'genuine' ? 'Asli' : 'Spoof'} — n={stats[k].total}</h3>
          <div class="big" class:badtxt={k === 'genuine' ? stats[k].rate > 0.03 : stats[k].rate > 0}>
            {stats[k].rate_name}: {stats[k].total ? pct(stats[k].rate) : '–'}
          </div>
          <div class="muted">Target: {k === 'genuine' ? '≤ 3%' : '0%'} · rata-rata {stats[k].avg_processing_ms.toFixed(0)} ms</div>
          <ul>{#each Object.entries(stats[k].by_outcome) as [code, n]}<li>{code}: {n}</li>{/each}</ul>
        </div>
      {/each}
    </section>
  {/if}

  <section>
    <h2>Log terbaru</h2>
    <div class="scroll">
      <table class="logs">
        <thead><tr><th>Waktu</th><th>Nama</th><th>Tujuan</th><th>Hasil</th><th>Live</th><th>Sim</th><th>Blur</th><th>MAD</th><th>LM</th><th>Y</th><th>σ</th><th>Glare</th><th>Asym</th><th>ms</th><th>Label</th></tr></thead>
        <tbody>
          {#each logs as l (l.id)}
            <tr class:alert={l.multi_account_device_alert}>
              <td>{new Date(l.created_at).toLocaleTimeString()}</td>
              <td>{l.name}</td><td>{l.purpose}</td>
              <td>{l.error_code ?? l.status}{l.would_reject_code ? ` (≈${l.would_reject_code})` : ''}</td>
              <td>{fmt(l.liveness_score)}</td><td>{fmt(l.similarity_score)}</td><td>{fmt(l.blur_score, 0)}</td>
              <td>{fmt(l.mad_face, 2)}</td><td>{fmt(l.landmark_shift_px, 2)}</td><td>{fmt(l.luma_mean, 0)}</td>
              <td>{fmt(l.luma_std, 0)}</td><td>{fmt(l.glare_ratio)}</td><td>{fmt(l.lr_asymmetry, 0)}</td><td>{l.processing_ms ?? '–'}</td>
              <td>
                <select value={l.label ?? ''} onchange={(e) => setLabel(l.id, e.currentTarget.value)}>
                  <option value="">–</option><option value="genuine">asli</option><option value="spoof">spoof</option>
                </select>
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
    <p class="muted small">Baris kuning = alert multi-account device. Export CSV untuk kalibrasi: lihat README.</p>
  </section>
</main>

<style>
  :global(body) { margin: 0; font-family: system-ui, sans-serif; background: #f6f6f4; color: #1d1d1b; }
  main { max-width: 1100px; margin: 0 auto; padding: 16px; }
  header { display: flex; gap: 8px; align-items: center; flex-wrap: wrap; }
  h1 { font-size: 1.3rem; margin: 0 8px 0 0; }
  h2 { font-size: 1.1rem; }
  h3 { font-size: 1rem; margin: 0 0 4px; }
  .badge { background: #2e7d32; color: #fff; padding: 2px 8px; border-radius: 4px; font-size: .8rem; }
  .badge.warn { background: #b26a00; }
  .grid { display: grid; grid-template-columns: minmax(0, 1fr) minmax(0, 1fr); gap: 16px; margin-top: 16px; }
  @media (max-width: 760px) { .grid { grid-template-columns: 1fr; } }
  /* Low-light ring: warm-white #FFF3E0 on the edge only, never full white (spec §2.2) */
  .cam { padding: 6px; border-radius: 12px; background: #222; transition: padding .2s, background .2s; }
  .cam.ring { padding: 14%; background: #FFF3E0; }
  video { width: 100%; display: block; border-radius: 8px; transform: scaleX(-1); background: #000; }
  .panel { display: flex; flex-direction: column; gap: 10px; }
  label { display: flex; flex-direction: column; gap: 4px; font-size: .9rem; }
  fieldset label { flex-direction: row; align-items: center; }
  fieldset { border: 1px solid #ccc; border-radius: 6px; display: flex; gap: 12px; flex-wrap: wrap; }
  .row { display: flex; gap: 8px; }
  .row input { flex: 1; }
  input, select, button { font: inherit; padding: 6px 10px; border-radius: 6px; border: 1px solid #bbb; background: #fff; }
  button { cursor: pointer; }
  button.primary { background: #1d1d1b; color: #fff; border-color: #1d1d1b; }
  button:disabled { opacity: .5; cursor: default; }
  button.link { border: none; background: none; text-decoration: underline; padding: 0; color: inherit; font-size: inherit; }
  .result { padding: 10px; border-radius: 6px; }
  .result.ok { background: #e3f2e5; }
  .result.bad { background: #fbe4e1; }
  .muted { color: #666; font-size: .85rem; margin: 0; }
  .small { font-size: .78rem; }
  .err { color: #b3261e; }
  table { border-collapse: collapse; width: 100%; font-size: .85rem; background: #fff; }
  th, td { padding: 4px 6px; border-bottom: 1px solid #e3e3e3; text-align: left; white-space: nowrap; }
  .scroll { overflow-x: auto; }
  tr.alert { background: #fff6cc; }
  .stats { display: grid; grid-template-columns: repeat(auto-fit, minmax(240px, 1fr)); gap: 16px; margin-top: 16px; }
  .stat { background: #fff; padding: 12px; border-radius: 8px; }
  .stat ul { margin: 6px 0 0; padding-left: 18px; font-size: .85rem; }
  .big { font-size: 1.2rem; font-weight: 600; }
  .badtxt { color: #b3261e; }
</style>
