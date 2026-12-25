import React from 'react';
import './index.css';

const DESIGNS = [
  { n: 22, name: 'Atlas, top bar', line: '/21 with every feature placed. Home, Library and Store in the top bar; downloads, needs attention, friends and a menu (activity, runners, plugins, storage, settings) on the right. Collections, filters and views in the library bar. Friends in a side panel.' },
  { n: 21, name: 'Atlas final', line: 'The game page: stores in one bar across the top, a Tune flyout, screenshots as a contact sheet. A switch in the top bar picks how far the game colour goes: accents only, or the whole app.' },
  { n: 16, name: 'Studio III', line: 'A game list with a sidebar that collapses to an icon rail (Ctrl B). Under Play, the real store page: screenshots with thumbnails, the full description with its pictures and clips, achievements.' },
  { n: 18, name: 'Monograph IV', line: 'The store page set as an article with a margin of pictures and achievements. Settings open on a blurred pane over the page, with the banner colour only as an accent.' },
];

export function Index() {
  return (
    <main className="ix">
      <h1>Platypus, design lab</h1>
      <p className="ix-lead">Same library, same behaviour, different worlds. Every screen is interactive: arrows or j/k move through the library, Ctrl K opens the command palette, Ctrl I toggles the inspector, Enter plays.</p>
      <ol>
        {DESIGNS.map((d) => (
          <li key={d.n}>
            <a href={`/${d.n}`}><span className="ix-n">/{d.n}</span><span className="ix-name">{d.name}</span><span className="ix-line">{d.line}</span></a>
          </li>
        ))}
      </ol>
      <p className="ix-foot">Art and store pages from Steam (snapshot). Library, sessions, saves and settings are illustrative.</p>
    </main>
  );
}
