import type { FormSession, FormSnapshot } from '../desk/form-session';
import { allDaily, checkForm, dropDaily, isMixed, type FormModel } from '../domain/form';
import { formRemarks, sentence } from '../domain/form-remarks';
import { Button, Note } from './parts';

interface MixedProps {
  model: FormModel;
  onFix: (change: (model: FormModel) => FormModel) => void;
}

function Mixed({ model, onFix }: MixedProps) {
  const left = dropDaily(model).rows.length;
  const daily = model.rows.length - left;
  return (
    <Note tone="warning">
      <p className="td-strong">One rule cannot hold both</p>
      <p>
        An indicator on minutes or hours is checked on ticks; a 1 day indicator or a fundamental is
        checked once a day.
      </p>
      <Button look="btn-outline btn-sm" onClick={() => onFix(allDaily)}>
        Use 1 day everywhere
      </Button>
      {left > 0 && (
        <Button look="btn-outline btn-sm" onClick={() => onFix(dropDaily)}>
          {`Remove the daily condition${daily > 1 ? 's' : ''}`}
        </Button>
      )}
    </Note>
  );
}

interface RuleReadsProps {
  session: FormSession;
  form: FormSnapshot;
  onFixed: () => void;
}

/** The rule in words, and what the trader should know before creating it. */
export function RuleReads({ session, form, onFixed }: RuleReadsProps) {
  const { model, tried, failed } = form;

  function fix(change: (model: FormModel) => FormModel) {
    session.edit(change);
    onFixed();
  }

  return (
    <div className="td-reads-text" aria-live="polite">
      <h3 className="cell-title">Your rule</h3>
      <p className="td-said">{sentence(model)}</p>
      {isMixed(model) && <Mixed model={model} onFix={fix} />}
      {formRemarks(model).map((remark) => (
        <p key={remark}>{remark}</p>
      ))}
      {failed && <Note tone="warning">{failed}</Note>}
      {tried && Object.keys(checkForm(model)).length > 0 && (
        <p className="td-bad">Something in the form still needs a value.</p>
      )}
    </div>
  );
}
