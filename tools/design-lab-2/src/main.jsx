import React from 'react';
import { createRoot } from 'react-dom/client';
import './base.css';
import './core/kit.css';
import './core/page.css';
import { Index } from './Index.jsx';
import D16 from './designs/d16/D16.jsx';
import D18 from './designs/d18/D18.jsx';
import D21 from './designs/d21/D21.jsx';
import D22 from './designs/d22/D22.jsx';

const PAGES = { 16: D16, 18: D18, 21: D21, 22: D22 };
const key = window.location.pathname.replace(/^\/+|\/+$/g, '');
const Page = PAGES[key] || Index;
document.title = PAGES[key] ? `Platypus /${key}` : 'Platypus — design lab 2';
createRoot(document.getElementById('root')).render(<Page />);
