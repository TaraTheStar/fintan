// SPDX-License-Identifier: AGPL-3.0-or-later

// The browser's side of the passkey ceremonies: making one when a device
// joins, signing in, unlocking, and approving one action.

import { api } from './api.js';
import { deviceSecret, forgetDeviceKey } from './devicekey.js';

const enc = (buf) => {
  const bytes = new Uint8Array(buf);
  let s = '';
  for (const b of bytes) s += String.fromCharCode(b);
  return btoa(s).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
};

const dec = (s) => {
  const pad = s.replace(/-/g, '+').replace(/_/g, '/');
  const bin = atob(pad + '='.repeat((4 - (pad.length % 4)) % 4));
  const out = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
  return out;
};

export function supported() {
  return typeof window.PublicKeyCredential === 'function' && !!navigator.credentials;
}

// explain turns what the browser throws into a sentence. A person who
// dismisses the prompt has not hit an error.
//
// Browsers give one error for "the person closed the prompt" and for "there
// was never a prompt, because nothing here can hold a passkey". Nobody
// closes a prompt in under a second, so the time taken tells them apart.
function explain(err, started) {
  if (err && err.name === 'NotAllowedError') {
    if (performance.now() - started < 1000) {
      return new Error(
        'The browser refused at once, without asking for a passkey. It has nothing it can use here: check that passkeys or security keys are turned on in this browser, and that the key is plugged in.',
      );
    }
    return new Error('The passkey prompt was dismissed or timed out.');
  }
  if (err && err.name === 'InvalidStateError') return new Error('This device already has a passkey for this box.');
  if (err && err.name === 'SecurityError') return new Error('The browser refused: this page is not at the address the box is configured for.');
  return err instanceof Error ? err : new Error('The passkey could not be used.');
}

function descriptors(list) {
  return (list || []).map((c) => ({ type: c.type, id: dec(c.id) }));
}

// Every ceremony asks the passkey for a secret (the PRF extension), from a
// salt the box names. The secret is what a person's conversations are
// sealed with, so each touch is also a chance to unlock.
function saltOf(pk) {
  const first = pk.extensions?.prf?.eval?.first;
  return first ? dec(first) : null;
}

function extensions(pk) {
  const first = saltOf(pk);
  return first ? { prf: { eval: { first } } } : undefined;
}

// answered reads what came back: the secret if there was one, and one word
// for the box to keep so the Devices page can say what this passkey does.
//
//   yes      a secret came back
//   enabled  the passkey was made able to give one, and has not yet
//   no       the passkey answered, with no secret
//   ignored  the browser left the question out of its answer altogether
function answered(cred) {
  let prf;
  try {
    prf = cred.getClientExtensionResults().prf;
  } catch {
    // A browser that cannot say has not answered.
  }
  if (!prf) return { prf: 'ignored', secret: null };
  const first = prf.results?.first;
  if (first) return { prf: 'yes', secret: new Uint8Array(first) };
  return { prf: prf.enabled ? 'enabled' : 'no', secret: null };
}

// join makes a passkey on this device and redeems a one-time link with it.
// It answers as signIn does.
export async function join(token, names) {
  const begin = await api.post('/api/join/begin', { token, ...names });
  const pk = begin.publicKey;
  let cred;
  const started = performance.now();
  try {
    cred = await navigator.credentials.create({
      publicKey: {
        ...pk,
        challenge: dec(pk.challenge),
        user: { ...pk.user, id: dec(pk.user.id) },
        excludeCredentials: descriptors(pk.excludeCredentials),
        extensions: extensions(pk),
      },
    });
  } catch (err) {
    throw explain(err, started);
  }
  const given = await proof(cred, pk);
  return settle(
    given,
    await api.post('/api/join/finish', {
      id: begin.id,
      attestationObject: enc(cred.response.attestationObject),
      clientDataJSON: enc(cred.response.clientDataJSON),
      ...given.body,
    }),
  );
}

// renew makes a post-quantum passkey in place of this device's own, from
// what approving passkey.renew answered, and answers as join does. Once the
// box has taken it, the passkey manager is told the old one is not known
// here any more, where the browser can say so.
export async function renew(begin) {
  const pk = begin.publicKey;
  let cred;
  const started = performance.now();
  try {
    cred = await navigator.credentials.create({
      publicKey: {
        ...pk,
        challenge: dec(pk.challenge),
        user: { ...pk.user, id: dec(pk.user.id) },
        excludeCredentials: descriptors(pk.excludeCredentials),
        extensions: extensions(pk),
      },
    });
  } catch (err) {
    // Here the same error also means the authenticator was asked and could
    // not make one, which is the common case while few can, and is often
    // only learned after a PIN or a touch.
    if (err && err.name === 'NotAllowedError') {
      throw new Error(
        'Either the prompt was closed, or this passkey manager or security key cannot make a post-quantum passkey yet; the browser does not say which. Security keys, iCloud Keychain and Google Password Manager cannot so far.',
      );
    }
    throw explain(err, started);
  }
  const given = await proof(cred, pk);
  const out = await settle(
    given,
    await api.post('/api/passkey/renew/finish', {
      id: begin.id,
      attestationObject: enc(cred.response.attestationObject),
      clientDataJSON: enc(cred.response.clientDataJSON),
      ...given.body,
    }),
  );
  try {
    await PublicKeyCredential.signalUnknownCredential?.({ rpId: pk.rp.id, credentialId: begin.replaces });
  } catch {
    // Only a tidying: the old passkey already opens nothing here.
  }
  return out;
}

// trouble is set when a ceremony had no secret to send: the passkey gave
// none and this browser would not keep a key in its place. The locked page
// says so, since no number of touches here will then unlock.
export const trouble = { noKey: false };

// proof is what goes to the box with a ceremony beyond the ceremony itself:
// the word for what the passkey answered, and a secret. The secret is the
// passkey's if it gave one, and otherwise what this device's own key gives.
// The box uses it to open this person's key and does not keep it.
async function proof(cred, pk) {
  const a = answered(cred);
  const id = enc(cred.rawId);
  const salt = saltOf(pk);
  const body = { prf: a.prf };
  let moved = false;
  trouble.noKey = false;
  if (a.secret) {
    body.secret = enc(a.secret);
    body.secretFrom = 'passkey';
    // A device that kept a key of its own before its passkey gave a
    // secret sends both, so the box can move it over to the passkey's.
    const old = salt && (await deviceSecret(id, salt, false));
    if (old) {
      body.deviceSecret = enc(old);
      moved = true;
    }
  } else if (salt && a.prf !== 'enabled') {
    // A passkey made able to give a secret gives it at its next touch, so
    // it is not given a key of its own in the meantime.
    const own = await deviceSecret(id, salt, true);
    if (own) {
      body.secret = enc(own);
      body.secretFrom = 'device';
    } else {
      trouble.noKey = true;
    }
  }
  return { body, id, moved };
}

// settle tidies up after a ceremony the box has answered.
async function settle(given, out) {
  if (given.moved && out && out.locked === false) await forgetDeviceKey(given.id);
  return out;
}

async function assert(begin) {
  const pk = begin.publicKey;
  let cred;
  const started = performance.now();
  try {
    cred = await navigator.credentials.get({
      publicKey: {
        ...pk,
        challenge: dec(pk.challenge),
        allowCredentials: descriptors(pk.allowCredentials),
        extensions: extensions(pk),
      },
    });
  } catch (err) {
    throw explain(err, started);
  }
  const given = await proof(cred, pk);
  return {
    given,
    body: {
      id: begin.id,
      credentialId: enc(cred.rawId),
      authenticatorData: enc(cred.response.authenticatorData),
      clientDataJSON: enc(cred.response.clientDataJSON),
      signature: enc(cred.response.signature),
      ...given.body,
    },
  };
}

// signIn, join and unlock each answer { locked, lock }: whether this device
// still has to be unlocked before anything is shown, and why.
export async function signIn() {
  const begin = await api.post('/api/signin/begin');
  const a = await assert(begin);
  return settle(a.given, await api.post('/api/signin/finish', a.body));
}

// unlock touches the passkey for its secret and nothing else. It is what a
// device does when it is signed in and the box no longer holds its
// person's key. With a recovery key, as its person typed it, the box opens
// the key with that and gives this device a copy of its own.
export async function unlock(recoveryKey = '') {
  const begin = await api.post('/api/unlock/begin');
  const a = await assert(begin);
  if (recoveryKey) a.body.recoveryKey = recoveryKey;
  return settle(a.given, await api.post('/api/unlock/finish', a.body));
}

// beginStartAgain asks the box what giving up on the key would do, and
// finishStartAgain does it: the sentence is the box's own, and what the
// touch approves is bound to it as an approval is.
export function beginStartAgain() {
  return api.post('/api/unlock/begin', { startAgain: true });
}

export async function finishStartAgain(begin) {
  const a = await assert(begin);
  return api.post('/api/unlock/finish', a.body);
}

// beginTouch asks the box what approving an action would do. The sentence
// it returns is built by the box from what it stored, and finishTouch runs
// that stored action: nothing this page sends afterwards can change it.
export function beginTouch(action, params) {
  return api.post('/api/touch/begin', { action, params });
}

export async function finishTouch(begin) {
  return api.post('/api/touch/finish', (await assert(begin)).body);
}
