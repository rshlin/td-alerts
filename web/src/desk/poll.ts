import { messageOf, type DeskApi } from '../api/client';
import type { Alert, Rule } from '../domain/types';
import type { DeskState } from './state';

// The rules and the feed are read once in so many polls.
const SLOW = 10;

interface PollOptions {
  desk: DeskState;
  api: DeskApi;
  overlapMs: number;
  // Publishes, but not between a press and its release.
  show: () => void;
}

export class Poll {
  private busy: number | null = null;

  constructor(private readonly options: PollOptions) {}

  async tick() {
    const { desk, show } = this.options;
    const { generation } = desk;
    if (!desk.live.user || this.busy === generation) return;
    this.busy = generation;
    if (desk.live.down !== null) {
      desk.set({ trying: true });
      show();
    }
    const changed = await this.attempt();
    if (this.busy === generation) this.busy = null;
    if (generation !== desk.generation) return;
    desk.set({ trying: false });
    if (this.isNewDay() || changed) show();
  }

  private async attempt(): Promise<boolean> {
    const { desk } = this.options;
    const here = desk.guard();
    const was = desk.live;
    try {
      const changed = await this.read(here);
      return changed || !was.loaded || was.down !== null;
    } catch (error) {
      if (!here()) return false;
      desk.beat = 0;
      const down = messageOf(error) || 'no answer';
      desk.set({ down });
      return was.down !== down || was.trying;
    }
  }

  private async read(here: () => boolean): Promise<boolean> {
    const { desk, api } = this.options;
    const { user } = desk.live;
    const made = desk.edits;
    const slow = this.isSlow();
    if (slow) void this.readFeed(here);
    const [alerts, listed] = await Promise.all([
      api.listAlerts(user, this.since()),
      slow || desk.watch > 0 ? api.listRules(user) : null,
    ]);
    if (!here()) return false;
    const rules = await this.rulesFor(alerts, listed, here);
    if (!here()) return false;
    // why: an answer asked for before a create or a delete would bring the old list back
    const current = made === desk.edits;
    const changed = rules !== null && current && this.takeRules(rules);
    desk.beat = current ? desk.beat + 1 : 0;
    const added = desk.takeAlerts(alerts);
    desk.set({ loaded: true, down: null, lastOk: Date.now() });
    return changed || added;
  }

  private isSlow() {
    const { live, beat } = this.options.desk;
    return !live.loaded || beat % SLOW === 0;
  }

  // An alert of a rule not known here: the rules are read again before the rule is called deleted.
  private async rulesFor(alerts: Alert[], listed: Rule[] | null, here: () => boolean) {
    const { desk, api } = this.options;
    const known = new Set((listed ?? desk.live.rules).map((rule) => rule.rule_id));
    const have = new Set(desk.live.alerts.map((a) => a.alert_id));
    const strange = alerts
      .filter((a) => !have.has(a.alert_id))
      .map((a) => a.rule_id)
      .filter((id) => !known.has(id) && !desk.gone.has(id));
    if (!strange.length) return listed;
    const rules = await api.listRules(desk.live.user);
    const there = new Set(rules.map((rule) => rule.rule_id));
    if (here()) for (const id of strange) if (!there.has(id)) desk.gone.add(id);
    return rules;
  }

  private takeRules(rules: Rule[]) {
    const { desk } = this.options;
    const settled = desk.live.unsure !== null;
    desk.watch = Math.max(0, desk.watch - 1);
    desk.set({ unsure: null });
    return desk.takeRules(rules) || settled;
  }

  private async readFeed(here: () => boolean) {
    const { desk, api, show } = this.options;
    const feed = await api.ready().catch(() => null);
    if (feed === null || !here() || feed === desk.live.feed) return;
    desk.set({ feed });
    if (desk.live.loaded) show();
  }

  // Asks again for the last seconds too: an alert saved late is not missed.
  private since() {
    const { loaded, alerts } = this.options.desk.live;
    const newest = loaded && alerts[0];
    if (!newest) return '';
    return new Date(Date.parse(newest.detected_at) - this.options.overlapMs).toISOString();
  }

  // Past midnight the same times need a date.
  private isNewDay() {
    const { desk } = this.options;
    const now = new Date();
    if (desk.live.now.toDateString() === now.toDateString()) return false;
    desk.set({ now });
    return true;
  }
}
