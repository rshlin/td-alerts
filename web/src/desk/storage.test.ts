import { expect, test } from 'vitest';

import { browserStorage } from './storage';

test('broken JSON reads as nothing', () => {
  localStorage.setItem('td-alerts:user', '{"anna');

  expect(browserStorage().get('user')).toBeNull();
});
