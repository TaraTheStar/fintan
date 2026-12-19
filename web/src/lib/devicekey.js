// SPDX-License-Identifier: AGPL-3.0-or-later

// The key a device keeps when its passkey gives no secret.
//
// It is made by this browser, cannot be read out of it, and is stored
// where the browser keeps a site's data. What the box is sent is not the
// key but what the key makes of a salt, which stands where a passkey's
// secret would: the box wraps this person's data key under it. A box taken
// alone therefore opens nothing, since the key is here.
//
// It is weaker than a passkey's secret in one way: clearing this site's
// data loses it. The device is then set going again by another of its
// person's devices.

const NAME = 'fintan';
const STORE = 'device-keys';

function open() {
  return new Promise((resolve, reject) => {
    const req = indexedDB.open(NAME, 1);
    req.onupgradeneeded = () => req.result.createObjectStore(STORE);
    req.onsuccess = () => resolve(req.result);
    req.onerror = () => reject(req.error);
  });
}

function run(db, mode, fn) {
  return new Promise((resolve, reject) => {
    const tx = db.transaction(STORE, mode);
    const req = fn(tx.objectStore(STORE));
    tx.oncomplete = () => resolve(req.result);
    tx.onerror = () => reject(tx.error);
    tx.onabort = () => reject(tx.error);
  });
}

// deviceSecret returns what this device's own key makes of a salt, for the
// passkey named by id. With make it makes the key if there is none; without
// it, a device that never kept one answers null. A browser that will not
// keep a key, as some private windows will not, answers null as well.
export async function deviceSecret(id, salt, make) {
  let db;
  try {
    db = await open();
    let key = await run(db, 'readonly', (s) => s.get(id));
    if (!key && make) {
      // Not extractable: the page can use the key and cannot read it, and
      // neither can a script that got into the page.
      const made = await crypto.subtle.generateKey({ name: 'HMAC', hash: 'SHA-256' }, false, ['sign']);
      await run(db, 'readwrite', (s) => s.put(made, id));
      // What is used is what was kept. A browser that took the key and
      // will not give it back would otherwise unlock once and never again.
      key = await run(db, 'readonly', (s) => s.get(id));
    }
    if (!key) return null;
    return new Uint8Array(await crypto.subtle.sign('HMAC', key, salt));
  } catch {
    return null;
  } finally {
    if (db) db.close();
  }
}

// forgetDeviceKey drops the key for a passkey that has begun giving a
// secret of its own, once the box has moved over to it.
export async function forgetDeviceKey(id) {
  let db;
  try {
    db = await open();
    await run(db, 'readwrite', (s) => s.delete(id));
  } catch {
    // Left where it is, it is sent beside the passkey's secret and ignored.
  } finally {
    if (db) db.close();
  }
}
