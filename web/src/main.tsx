import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';

import '../../design/src/tokens.css';
import '../../design/src/ui.css';
import '../../design/src/desk.css';
import { httpApi } from './api/client';
import { App } from './App';
import './base.css';
import { browserStorage } from './desk/storage';
import { createDeskStore } from './desk/store';

const root = document.getElementById('root');
if (!root) throw new Error('index.html has no #root');

const store = createDeskStore({ api: httpApi(), storage: browserStorage() });

createRoot(root).render(
  <StrictMode>
    <App store={store} />
  </StrictMode>,
);
