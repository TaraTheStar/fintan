import { writeFileSync } from 'node:fs';
import { defineConfig } from 'vite';
import { svelte } from '@sveltejs/vite-plugin-svelte';

// Writes down which packages the page is made of, for the licences that go
// with a release. Read off the build, since a package brings others along.
const packages = {
  name: 'packages',
  generateBundle() {
    const names = new Set();
    for (const id of this.getModuleIds()) {
      const m = /.*node_modules\/((?:@[^/]+\/)?[^/]+)\//.exec(id);
      if (m) names.add(m[1]);
    }
    writeFileSync('packages.txt', [...names].sort().join('\n') + '\n');
  },
};

export default defineConfig({
  plugins: [svelte(), packages],
  build: {
    outDir: 'dist',
    emptyOutDir: false,
    // Nothing is inlined as a data: address. The page's content policy
    // allows fonts and scripts from the box only, and an inlined font would
    // be refused by it.
    assetsInlineLimit: 0,
    modulePreload: { polyfill: false },
    target: 'es2022',
  },
});
