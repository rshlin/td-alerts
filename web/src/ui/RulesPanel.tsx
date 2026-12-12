import type { DeskSnapshot } from '../desk/store';
import { firedAt } from '../domain/alerts';
import { whyNoTest } from '../domain/backtest';
import { conditionText, plural, rowTitle, titleOf } from '../domain/rule-text';
import type { Rule } from '../domain/types';
import { Badge, Button, LinkButton, RuleBadge, Tickers } from './parts';
import type { Search } from './search';

interface RuleItemProps {
  desk: DeskSnapshot;
  rule: Rule;
  onOpen: (id: string, backtest?: boolean) => void;
}

function RuleItem({ desk, rule, onOpen }: RuleItemProps) {
  const fired = desk.alerts.filter((a) => a.rule_id === rule.rule_id);
  const [last] = fired;
  const added = desk.added === rule.rule_id;
  const condition = conditionText(rule.condition);
  return (
    <li className={added ? 'td-added' : undefined}>
      <button
        type="button"
        className="td-row td-rule"
        data-rule={rule.rule_id}
        title={`${rule.symbols.join(', ')} ${condition}`}
        onClick={() => onOpen(rule.rule_id)}
      >
        <span className="td-line">
          <Tickers symbols={rule.symbols} />
          <RuleBadge rule={rule} />
          {added && <Badge tone="success">New</Badge>}
        </span>
        <span className="td-main">
          <b>{rowTitle(rule)}</b>
          {rule.name && <small>{condition}</small>}
        </span>
        <span className="td-dim">
          {last
            ? `Fired ${plural(fired.length, 'time')}, last ${firedAt(last, rule, desk.now)}`
            : 'Not fired yet'}
        </span>
      </button>
      {added && !whyNoTest(rule) && (
        <div className="td-after">
          <LinkButton onClick={() => onOpen(rule.rule_id, true)}>Backtest it</LinkButton>
        </div>
      )}
    </li>
  );
}

interface RulesPanelProps {
  desk: DeskSnapshot;
  search: Search;
  onNew: () => void;
  onOpen: (id: string, backtest?: boolean) => void;
}

export function RulesPanel({ desk, search, onNew, onOpen }: RulesPanelProps) {
  const found = desk.rules
    .filter((rule) => search.hit(titleOf(rule), conditionText(rule.condition), ...rule.symbols))
    .reverse();
  const total = plural(desk.rules.length, 'rule');
  return (
    <section className="cell td-panel" aria-label="Rules">
      <div className="td-panel-head">
        <h2 className="cell-title">Watching</h2>
        <span className="td-dim">{search.text.trim() ? `${found.length} of ${total}` : total}</span>
      </div>
      {!desk.rules.length && (
        <div className="td-none">
          <p className="cell-title">No rules are watching</p>
          <p className="td-dim">Past alerts stay. Nothing new can fire until you add a rule.</p>
          <Button look="btn-outline btn-sm" onClick={onNew}>
            New rule
          </Button>
        </div>
      )}
      {desk.rules.length > 0 && !found.length && (
        <div className="td-none">
          <p className="td-dim">{`No rules match “${search.text}”.`}</p>
        </div>
      )}
      {found.length > 0 && (
        <ul className="td-list">
          {found.map((rule) => (
            <RuleItem key={rule.rule_id} desk={desk} rule={rule} onOpen={onOpen} />
          ))}
        </ul>
      )}
    </section>
  );
}
