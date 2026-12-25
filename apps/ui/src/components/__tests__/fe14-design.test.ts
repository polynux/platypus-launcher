// @ts-nocheck — node fs/path guard test, outside the app's DOM tsconfig.
import { describe, it, expect } from 'vitest';
import fs from 'node:fs';
import path from 'node:path';

const root = path.join(__dirname, '../..');
const src = (p: string) => fs.readFileSync(path.join(root, p), 'utf8');
const sources = (dir: string) => fs.readdirSync(path.join(root, dir))
  .filter((f) => f.endsWith('.tsx') && !f.endsWith('.test.tsx'))
  .map((f) => `${dir}/${f}`);

describe('FE-14 design drift guards', () => {
  it('ach-grid keeps its tile sizing', () => {
    const css = src('style.css');
    expect(css).toContain('minmax(190px,220px)');
  });

  it('defines the token-set-v1 semantic colors and radii', () => {
    const css = src('style.css');
    for (const token of [
      '--color-surface:', '--color-surface-strong:', '--color-hairline:',
      '--color-text-muted:', '--color-danger:', '--color-focus:',
    ]) expect(css).toContain(token);
    for (const token of ['--radius-chip:', '--radius-card:', '--radius-panel:']) expect(css).not.toContain(token);
  });

  it('does not reintroduce migrated raw palette classes', () => {
    const files = [
      'App.tsx', 'components/ui.tsx', 'components/Sidebar.tsx',
      'components/Shell.tsx',
      'components/JobProgress.tsx', 'components/Modal.tsx',
      'components/Dashboard.tsx', 'components/LibraryView.tsx',
      'components/SettingsModal.tsx',
      'components/PluginsView.tsx', 'components/CommandPalette.tsx',
      ...sources('components/ds'),
      // The Workshop badge of the classic page still has them.
      ...sources('components/game').filter((f) => !f.endsWith('/sections.tsx')),
    ];
    const rawPalette = /(?:text-white\/(?:90|70|60|55|40)|placeholder-white\/55|bg-white\/\[(?:0\.(?:03|04|045|05|06))\]|ring-white\/\[(?:0\.(?:06|07|08))\]|(?:border|divide)-white\/\[(?:0\.(?:05|06|07))\]|(?:bg|text|ring|border|divide)-amber-(?:300|400)|(?:bg|text|ring|border|divide)-(?:red-(?:400|500)|orange-400|sky-300|violet-400)|(?:bg|text)-\[#(?:191410|130f0a|ece6da|7dd3fc|a78bfa)\])/;
    for (const file of files) {
      expect(src(file).match(rawPalette), `${file} contains a raw palette class`).toBeNull();
    }
  });

  // White, black and the warm hues break the light and black schemes.
  it('the dialogs and the Plugins page use theme colours only', () => {
    for (const name of [
      'RedeemDialog', 'AddGameModal', 'InstallDialog', 'InstallOptionsDialog', 'CopyCompareDialog', 'TermsDialog',
      'CollectionsDialog', 'CloudSavesConflict', 'CloudSavesHost', 'MoveDialog', 'CommandPalette', 'FriendsModal', 'PluginsView',
      'AtlasPlugins', 'ErrorNotice', 'ui',
    ]) {
      expect(src(`components/${name}.tsx`).match(/(?:text|ring|border|placeholder)-white|bg-white\/|(?:text|bg)-red-|text-orange|(?:amber|sky|emerald)-/), name).toBeNull();
    }
  });
});
