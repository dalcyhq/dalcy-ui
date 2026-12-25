"use strict";

// A clip is one video source that grows: the player shows it as a single video while sections are added. It uses the
// browser's Media Source API, which takes fragmented MP4 only, so each section, a plain MP4 file, is repacked first.
const C = {};

// C.PLAYER_BYTES is about how much a clip keeps in the player. Browsers refuse more than some 150 MB of video there.
C.PLAYER_BYTES = 100 * 1024 * 1024;

C.source = () => globalThis.ManagedMediaSource || globalThis.MediaSource || null;

const u32 = (...values) => {
  const out = new DataView(new ArrayBuffer(values.length * 4));
  values.forEach((v, i) => out.setUint32(i * 4, v));
  return new Uint8Array(out.buffer);
};
const joined = (parts) => {
  const out = new Uint8Array(parts.reduce((n, p) => n + p.length, 0));
  let at = 0;
  for (const part of parts) { out.set(part, at); at += part.length; }
  return out;
};
const box = (type, ...parts) => {
  const body = joined(parts);
  return joined([u32(body.length + 8), Uint8Array.from(type, (ch) => ch.charCodeAt(0)), body]);
};

// boxes lists the boxes between from and to: type, the whole box (all) and its content (body).
const boxes = (bytes, from = 0, to = bytes.length) => {
  const list = [], view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
  while (from + 8 <= to) {
    let size = view.getUint32(from), head = 8;
    if (size === 1) [size, head] = [Number(view.getBigUint64(from + 8)), 16];
    if (size === 0) size = to - from;
    if (size < head || from + size > to) throw new Error("the section is not a valid MP4 file");
    list.push({ type: String.fromCharCode(...bytes.subarray(from + 4, from + 8)), all: bytes.subarray(from, from + size),
      body: bytes.subarray(from + head, from + size) });
    from += size;
  }
  return list;
};
const child = (bytes, ...path) => path.reduce((at, type) => at && boxes(at).find((b) => b.type === type)?.body, bytes);

// table reads a box of rows of n 32-bit numbers after a header of skip bytes, with the row count just before them.
const table = (body, n, skip = 8) => {
  if (!body) return [];
  const view = new DataView(body.buffer, body.byteOffset, body.byteLength), count = view.getUint32(skip - 4);
  return Array.from({ length: count }, (_, i) =>
    Array.from({ length: n }, (_, k) => view.getUint32(skip + (i * n + k) * 4)));
};

// track reads one track's samples in order: offset, size, duration, shift (presentation minus decode time) and key.
const track = (trak) => {
  const tkhd = child(trak, "tkhd"), mdhd = child(trak, "mdia", "mdhd"), stbl = child(trak, "mdia", "minf", "stbl");
  const at = (body, v0, v1) => new DataView(body.buffer, body.byteOffset).getUint32(body[0] ? v1 : v0);
  const get = (type) => child(stbl, type), runs = (rows) => rows.flatMap(([count, value]) => Array(count).fill(value));
  const sizes = get("stsz"), fixed = new DataView(sizes.buffer, sizes.byteOffset).getUint32(4);
  const count = new DataView(sizes.buffer, sizes.byteOffset).getUint32(8);
  const size = fixed ? Array(count).fill(fixed) : table(sizes, 1, 12).flat();
  const duration = runs(table(get("stts"), 2)), shift = runs(table(get("ctts"), 2)).map((v) => v | 0);
  const keys = get("stss") && new Set(table(get("stss"), 1).flat());
  const chunks = get("stco") ? table(get("stco"), 1).flat() : table(get("co64"), 2).map(([hi, lo]) => hi * 2 ** 32 + lo);
  const perChunk = table(get("stsc"), 3), samples = [];
  chunks.forEach((offset, i) => {
    const row = perChunk.findLast(([first]) => first <= i + 1);
    for (let k = 0; k < row[1] && samples.length < count; k++) {
      const n = samples.length;
      samples.push({ offset, size: size[n], duration: duration[n], shift: shift[n] || 0,
        key: !keys || keys.has(n + 1) });
      offset += size[n];
    }
  });
  // The edit list says how much of the track's start is not to be shown, such as the encoder's lead-in to the sound.
  const elst = child(trak, "edts", "elst");
  const starts = elst ? table(elst, elst[0] ? 5 : 3).map((row) => elst[0] ? row[3] : row[1]) : [];
  return { trak, id: at(tkhd, 12, 20), scale: at(mdhd, 12, 20), samples,
    lead: starts.find((v) => v !== 0xffffffff) || 0 }; // 0xffffffff is an empty edit
};

const codec = (stsd) => {
  const entry = boxes(stsd.subarray(8))[0];
  if (entry.type !== "avc1") return entry.type === "mp4a" ? "mp4a.40.2" : entry.type;
  const avcC = child(entry.body.subarray(78), "avcC");
  return "avc1." + [...avcC.subarray(1, 4)].map((b) => b.toString(16).padStart(2, "0")).join("");
};

// C.fragment repacks a plain MP4 file as a fragmented one with the same encoded video and sound. Its first frame is at
// C.LEAD seconds, so that a lead-in before that frame has a time that is not negative.
C.LEAD = 1;
C.fragment = (bytes) => {
  const top = boxes(bytes), moov = top.find((b) => b.type === "moov")?.body, ftyp = top.find((b) => b.type === "ftyp");
  if (!moov || !ftyp) throw new Error("the section is not a complete MP4 file");
  const tracks = boxes(moov).filter((b) => b.type === "trak").map((b) => track(b.body)).filter((t) => t.samples.length);
  const none = u32(0, 0);
  const trak = (t) => box("trak", ...boxes(t.trak).filter((b) => b.type === "tkhd").map((b) => b.all),
    box("mdia", ...boxes(child(t.trak, "mdia")).filter((b) => b.type !== "minf").map((b) => b.all),
      box("minf", ...boxes(child(t.trak, "mdia", "minf")).filter((b) => b.type !== "stbl").map((b) => b.all),
        box("stbl", boxes(child(t.trak, "mdia", "minf", "stbl")).find((b) => b.type === "stsd").all,
          box("stts", none), box("stsc", none), box("stsz", u32(0, 0, 0)), box("stco", none)))));
  const init = joined([ftyp.all, box("moov", boxes(moov).find((b) => b.type === "mvhd").all, ...tracks.map(trak),
    box("mvex", ...tracks.map((t) => box("trex", u32(0, t.id, 1, 0, 0, 0)))))]);
  const moof = (dataAt) => {
    let offset = dataAt;
    return box("moof", box("mfhd", u32(0, 1)), ...tracks.map((t) => {
      const start = C.LEAD * t.scale - t.lead, rows = t.samples.flatMap((s) =>
        [s.duration, s.size, s.key ? 0x02000000 : 0x01010000, s.shift]);
      const run = box("trun", u32(0x01000f01, t.samples.length, offset, ...rows));
      offset += t.samples.reduce((n, s) => n + s.size, 0);
      return box("traf", box("tfhd", u32(0x00020000, t.id)),
        box("tfdt", u32(0x01000000, Math.floor(start / 2 ** 32), start >>> 0)), run);
    }));
  };
  const data = tracks.flatMap((t) => t.samples.map((s) => bytes.subarray(s.offset, s.offset + s.size)));
  const codecs = tracks.map((t) => codec(child(t.trak, "mdia", "minf", "stbl", "stsd"))).join(", ");
  return { type: `video/mp4; codecs="${codecs}"`,
    bytes: joined([init, moof(moof(0).length + 8), box("mdat", ...data)]) };
};

// C.open starts an empty clip at fps frames a second. A section is { from, to, blob }: frames from up to but not
// including to, and its MP4 file, or no blob when the page does not hold it. position returns the frame that the user
// watches or waits for; the clip keeps the sections around it in the player. changed runs after each change to what the
// player holds, failed after an error that ends the clip.
C.open = (fps, position, changed, failed) => {
  const media = new (C.source())(), url = URL.createObjectURL(media);
  let sections = [], growing = true, buffer = null, busy = false, closed = false;
  // The player rounds times, so they are compared with a tolerance. It is a part of a frame, since a section may have
  // one frame only.
  const frame = 1 / fps, slack = frame / 100;
  // given names the sections that the player took. The player's own ranges cannot tell alone that it holds a section of
  // a frame or two, since a browser joins ranges over such a gap, but they tell when the browser dropped one.
  const given = new Set(), name = (from, to) => from + "-" + to;
  const holds = (from, to) => {
    if (!buffer || !media.sourceBuffers.length || !given.has(name(from, to))) return false;
    for (let i = 0; i < buffer.buffered.length; i++) {
      const start = buffer.buffered.start(i), end = buffer.buffered.end(i);
      if (start <= from / fps + frame / 4 && end >= to / fps - frame / 4) return true;
    }
    return false;
  };
  // near lists the sections to keep in the player: the watched one and the next, then more after them, then the ones
  // before them.
  const near = () => {
    const at = position(), list = [];
    const after = sections.filter((s) => s.to > at), before = sections.filter((s) => s.to <= at).reverse();
    let room = C.PLAYER_BYTES;
    for (const [some, share] of [[after, 0.7], [before, 1]]) {
      for (const s of some) {
        if (!s.blob) continue;
        if (list.length > 1 && room - s.blob.size < C.PLAYER_BYTES * (1 - share)) break;
        room -= s.blob.size;
        list.push(s);
      }
    }
    return list;
  };
  const settled = (action) => new Promise((ok, fail) => {
    const done = (e) => {
      buffer.removeEventListener("updateend", done);
      buffer.removeEventListener("error", done);
      if (e.type === "error") fail(new Error("the browser could not read a section")); else ok();
    };
    buffer.addEventListener("updateend", done);
    buffer.addEventListener("error", done);
    try { action(); } catch (err) { done({ type: "updateend" }); fail(err); }
  });
  const append = async (s) => {
    const part = C.fragment(new Uint8Array(await s.blob.arrayBuffer()));
    if (closed) return;
    if (!buffer) buffer = media.addSourceBuffer(part.type);
    buffer.appendWindowStart = 0;
    buffer.appendWindowEnd = s.to / fps + slack;
    buffer.appendWindowStart = Math.max(0, s.from / fps - slack);
    buffer.timestampOffset = s.from / fps - C.LEAD;
    await settled(() => buffer.appendBuffer(part.bytes));
    given.add(name(s.from, s.to));
  };
  // step makes one change to the player and reports whether it made one.
  const step = async () => {
    const keep = near(), end = sections.reduce((n, s) => Math.max(n, s.to), 0) / fps;
    const extra = sections.find((s) => !keep.includes(s) && holds(s.from, s.to));
    const next = keep.find((s) => !holds(s.from, s.to));
    if (extra && next) {
      given.delete(name(extra.from, extra.to));
      await settled(() => buffer.remove(extra.from / fps, extra.to / fps));
      return true;
    }
    if (next) {
      await append(next);
      if (!closed && !holds(next.from, next.to)) throw new Error("the browser did not take a section");
      return true;
    }
    // Until its end is final and in the player, a clip is a little longer than its last section. The player then waits
    // at the end of that section, where it would otherwise stop, and start over at frame 0 when the user plays on.
    if (media.readyState === "open" && !(media.duration >= end + frame / 4)) media.duration = end + frame / 2;
    const last = sections.at(-1);
    if (!growing && media.readyState === "open" && last && holds(last.from, last.to)) media.endOfStream();
    return false;
  };
  const tend = async () => {
    if (busy || closed || media.readyState === "closed") return;
    busy = true;
    try {
      while (!closed && await step()) changed();
      if (!closed) changed();
    } catch (err) {
      if (!closed) failed(err);
    } finally { busy = false; }
  };
  media.addEventListener("sourceopen", () => void tend());
  return { url, tend, holds,
    // set gives the clip its sections, in order, and whether more will come.
    set: (list, more) => { [sections, growing] = [list, more]; void tend(); },
    close: () => { closed = true; URL.revokeObjectURL(url); } };
};
