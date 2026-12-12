import type { DeskSnapshot } from '../desk/store';
import { isDaily, isNews, lag } from '../domain/alerts';
import { parts } from '../domain/rule-class';
import { conditionText } from '../domain/rule-text';
import { day, full } from '../domain/time';
import type { Alert, Rule } from '../domain/types';
import { valueRows } from '../domain/values';
import {
  Button,
  ConditionTree,
  LinkButton,
  Pairs,
  RuleBadge,
  ruleIn,
  ruleTitle,
  Ticker,
  type Pair,
} from './parts';

function NewsLine({ alert }: { alert: Alert }) {
  const title = String(alert.values?.title);
  const url = String(alert.values?.url ?? '');
  return (
    <p className="td-news">
      {/^https?:\/\//i.test(url) ? (
        <a href={url} target="_blank" rel="noopener noreferrer">
          {title}
        </a>
      ) : (
        title
      )}
    </p>
  );
}

const isNested = (rule: Rule) => parts(rule.condition)?.some((part) => parts(part)) ?? false;

const sentenceOf = (alert: Alert, rule: Rule) => `${alert.symbol} ${conditionText(rule.condition)}`;

function headingOf(desk: DeskSnapshot, alert: Alert, rule?: Rule) {
  if (isNews(alert)) return 'New press release';
  return rule ? rule.name || sentenceOf(alert, rule) : ruleTitle(desk, alert.rule_id);
}

function RuleText({ alert, rule }: { alert: Alert; rule?: Rule }) {
  if (!rule)
    return (
      <p className="td-dim">
        The rule was deleted, so its condition is no longer known. Its alerts stay.
      </p>
    );
  if (rule.name || isNews(alert)) return <p>{sentenceOf(alert, rule)}</p>;
  return isNested(rule) ? <ConditionTree condition={rule.condition} /> : null;
}

function timesOf(alert: Alert, rule?: Rule): Pair[] {
  const delay = lag(alert, rule);
  const fired: Pair = isDaily(alert, rule)
    ? ['Daily candle', day(alert.triggered_at.slice(0, 10))]
    : [isNews(alert) ? 'Published' : 'Triggered', full(alert.triggered_at)];
  return [
    fired,
    ['Detected', full(alert.detected_at)],
    ...(delay ? [['Delay', delay] as Pair] : []),
  ];
}

interface AlertDetailProps {
  desk: DeskSnapshot;
  alert: Alert;
  onBack?: () => void;
  onOpenRule: (id: string) => void;
}

export function AlertDetail({ desk, alert, onBack, onOpenRule }: AlertDetailProps) {
  const rule = ruleIn(desk, alert.rule_id);
  const values = valueRows(alert.values, rule);
  return (
    <>
      {onBack && (
        <LinkButton className="td-start" onClick={onBack}>
          ← Back to the rule
        </LinkButton>
      )}
      <div className="td-line">
        <Ticker symbol={alert.symbol} />
        {rule && <RuleBadge rule={rule} />}
      </div>
      <h2 className="page-title td-clamp">{headingOf(desk, alert, rule)}</h2>
      {isNews(alert) && <NewsLine alert={alert} />}
      <RuleText alert={alert} rule={rule} />
      {values.length > 0 && (
        <>
          <h3 className="cell-title">Values when it fired</h3>
          <Pairs rows={values.map(({ label, text, missing }) => [label, text, !missing])} />
        </>
      )}
      <h3 className="cell-title">Time</h3>
      <Pairs rows={timesOf(alert, rule)} />
      {rule && !onBack && (
        <Button look="btn-outline td-start" onClick={() => onOpenRule(rule.rule_id)}>
          Open rule
        </Button>
      )}
    </>
  );
}
