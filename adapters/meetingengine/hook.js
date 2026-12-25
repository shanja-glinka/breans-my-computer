// Runs in every frame of the meeting page before its own scripts. It keeps the bot silent and unseen on camera, takes the
// incoming sound of every WebRTC audio track as 16 kHz mono s16le, and hands it to the engine through a DevTools binding.
// Nothing is sent anywhere else. Hooking RTCPeerConnection follows vexa (Apache-2.0, webrtc-audio-hook.ts) and
// telemost-rec-bot (MIT, inject.js); reading who speaks from Telemost signalling follows telemost-rec-bot (MIT, inject.js).
(function (config) {
  'use strict';
  if (window.__meetingHook) return;
  const state = {};
  Object.defineProperty(window, '__meetingHook', { value: state });
  const emit = (message) => {
    const send = window.__breansMeeting;
    if (typeof send === 'function') {
      try { send(JSON.stringify(message)); } catch (error) { /* the engine is gone */ }
    }
  };

  // The microphone is a silent track and there is no camera: no device of the computer is ever opened.
  const media = navigator.mediaDevices;
  if (media && !config.devices) {
    let silent = null;
    const refuse = (name) => Promise.reject(new DOMException('Permission denied', name));
    media.getUserMedia = (constraints) => {
      if (!constraints || !constraints.audio) return refuse('NotAllowedError');
      try {
        if (!silent) silent = new AudioContext().createMediaStreamDestination().stream;
        const stream = silent.clone();
        stream.getTracks().forEach((track) => { track.enabled = false; });
        return Promise.resolve(stream);
      } catch (error) {
        return refuse('NotFoundError');
      }
    };
    media.getDisplayMedia = () => refuse('NotAllowedError');
    for (const legacy of ['getUserMedia', 'webkitGetUserMedia']) {
      if (navigator[legacy]) navigator[legacy] = (constraints, ok, fail) => { if (fail) fail(new DOMException('Permission denied', 'NotAllowedError')); };
    }
  }

  const RATE = 16000;
  const WINDOW = 320; // 20 ms
  const PRE_ROLL = 15; // windows kept from before the voice
  const HANG = 40; // windows sent after the voice, so that a pause is heard as one
  const FLUSH = 8000; // 0.5 s

  const base64 = (bytes) => {
    let text = '';
    for (let i = 0; i < bytes.length; i += 0x8000) text += String.fromCharCode.apply(null, bytes.subarray(i, i + 0x8000));
    return btoa(text);
  };

  // gate drops silence before it costs memory and sends voiced stretches in half-second pieces.
  const gate = (id) => {
    let part = new Float32Array(WINDOW);
    let filled = 0;
    let quiet = HANG + 1;
    let before = [];
    let out = [];
    let length = 0;
    const flush = () => {
      if (!length) return;
      const pcm = new Int16Array(length);
      let at = 0;
      for (const w of out) for (let i = 0; i < w.length; i++) pcm[at++] = Math.max(-32768, Math.min(32767, Math.round(w[i] * 32767)));
      emit({ type: 'audio', id, t: Date.now() - Math.round(length / 16), pcm: base64(new Uint8Array(pcm.buffer)) });
      out = [];
      length = 0;
    };
    const take = (w) => { out.push(w); length += w.length; };
    const close = (w) => {
      let peak = 0;
      for (let i = 0; i < w.length; i++) peak = Math.max(peak, Math.abs(w[i]));
      if (peak > 0.003) {
        if (quiet > HANG) { before.forEach(take); before = []; }
        quiet = 0;
      } else {
        quiet++;
      }
      if (quiet <= HANG) {
        take(w);
        if (length >= FLUSH || quiet === HANG) flush();
      } else {
        before.push(w);
        if (before.length > PRE_ROLL) before.shift();
      }
    };
    return {
      push(samples) {
        for (let i = 0; i < samples.length; i++) {
          part[filled++] = samples[i];
          if (filled === WINDOW) { close(part); part = new Float32Array(WINDOW); filled = 0; }
        }
      },
      flush,
    };
  };

  // resampler averages the source samples of each 16 kHz sample, keeping its phase between frames.
  const resampler = () => {
    let sum = 0, count = 0, phase = 0;
    return (data) => {
      const n = data.numberOfFrames;
      const mono = new Float32Array(n);
      const plane = new Float32Array(n);
      for (let channel = 0; channel < data.numberOfChannels; channel++) {
        data.copyTo(plane, { planeIndex: channel, format: 'f32-planar' });
        for (let i = 0; i < n; i++) mono[i] += plane[i] / data.numberOfChannels;
      }
      const ratio = data.sampleRate / RATE;
      const out = [];
      for (let i = 0; i < n; i++) {
        sum += mono[i];
        count++;
        phase++;
        while (phase >= ratio) {
          out.push(count ? sum / count : mono[i]);
          sum = 0;
          count = 0;
          phase -= ratio;
        }
      }
      return out;
    };
  };

  const seen = new Set();
  // live counts the incoming audio tracks that are open now.
  state.live = () => seen.size;
  const attach = async (track) => {
    if (!track || track.kind !== 'audio' || seen.has(track.id) || seen.size >= 64) return;
    if (typeof MediaStreamTrackProcessor !== 'function') { emit({ type: 'error', error: 'no_track_processor' }); return; }
    seen.add(track.id);
    try {
      // The browser plays out a remote track only while an element holds it.
      const sink = new Audio();
      sink.muted = true;
      sink.srcObject = new MediaStream([track]);
      sink.play().catch(() => {});
      const reader = new MediaStreamTrackProcessor({ track }).readable.getReader();
      const voice = gate(track.id);
      const convert = resampler();
      for (;;) {
        const { value, done } = await reader.read();
        if (done) break;
        try { voice.push(convert(value)); } finally { value.close(); }
      }
      voice.flush();
      sink.srcObject = null;
    } catch (error) {
      emit({ type: 'error', error: 'capture_failed' });
    } finally {
      seen.delete(track.id);
    }
  };

  const Peer = window.RTCPeerConnection;
  if (Peer) {
    const Hooked = class RTCPeerConnection extends Peer {
      constructor(...args) {
        super(...args);
        this.addEventListener('track', (event) => { attach(event.track); });
      }
    };
    window.RTCPeerConnection = Hooked;
    if (window.webkitRTCPeerConnection) window.webkitRTCPeerConnection = Hooked;
  }

  // Telemost mixes everybody into one track; its signalling says who is in the meeting and who speaks.
  if (config.telemost && window.WebSocket) {
    const people = new Map();
    const speaking = new Set();
    let self = null;
    const nameOf = (d) => String((d && (d.meta || d.participantMeta || d.participantAttributes || {}).name) || (d && (d.name || d.displayName)) || '');
    const report = () => emit({ type: 'speaking', t: Date.now(), names: [...speaking].filter((id) => id !== self).map((id) => people.get(id) || '') });
    const signal = (event) => {
      if (typeof event.data !== 'string' || event.data.charCodeAt(0) !== 123) return;
      let m;
      try { m = JSON.parse(event.data); } catch (error) { return; }
      try {
        if (m.updateDescription) {
          people.clear();
          for (const d of m.updateDescription.description || []) people.set(d.id, nameOf(d));
        }
        if (m.upsertDescription) for (const d of m.upsertDescription.description || []) people.set(d.id, nameOf(d));
        let changed = false;
        if (m.removeDescription) for (const id of m.removeDescription.descriptionId || []) {
          people.delete(id);
          changed = speaking.delete(id) || changed;
        }
        if (m.slotsConfig && Array.isArray(m.slotsConfig.slots)) {
          for (const slot of m.slotsConfig.slots) {
            const id = slot.participant && slot.participant.participantId;
            if (!id || !!slot.vad === speaking.has(id)) continue;
            if (slot.vad) speaking.add(id); else speaking.delete(id);
            changed = true;
          }
        }
        if (changed) report();
      } catch (error) { /* an unknown message */ }
    };
    const Socket = window.WebSocket;
    window.WebSocket = class WebSocket extends Socket {
      constructor(...args) {
        super(...args);
        this.addEventListener('message', signal);
      }
      send(data) {
        if (typeof data === 'string' && data.includes('"hello"')) {
          try {
            const m = JSON.parse(data);
            if (m.hello) { self = m.hello.participantId || self; people.clear(); speaking.clear(); report(); }
          } catch (error) { /* not the hello */ }
        }
        return super.send(data);
      }
    };
    state.participants = () => [...people].filter(([id]) => id !== self).map(([, name]) => name);
  }
})
