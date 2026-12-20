// SPDX-License-Identifier: AGPL-3.0-or-later
import '@fontsource/lora/500.css';
import '@fontsource/lora/600.css';
import '@fontsource/lora/500-italic.css';
import '@fontsource/jetbrains-mono/400.css';
import '@fontsource/jetbrains-mono/500.css';
import './app.css';
import { mount } from 'svelte';
import App from './App.svelte';
import { go } from './lib/state.svelte.js';
import { register } from './lib/push.js';

// Before anything is drawn, so a person who chose a theme never sees the
// other one flash past. The content policy allows no inline script, so this
// is the earliest it can run.
try {
  const theme = localStorage.getItem('fintan-theme');
  if (theme === 'dark' || theme === 'light') document.documentElement.dataset.theme = theme;
} catch {
  // No storage: the system's theme stands.
}

mount(App, { target: document.getElementById('app') });
register(go);
