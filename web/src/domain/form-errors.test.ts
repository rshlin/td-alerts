import { expect, test } from 'vitest';

import { addRow, blankForm } from './form';
import { placeEngineError } from './form-errors';

test('puts the reason of the engine beside the side it names', () => {
  expect(placeEngineError('condition.all[1].right: missing', addRow(blankForm()))).toEqual({
    errors: { '1.right': 'missing' },
  });
});
