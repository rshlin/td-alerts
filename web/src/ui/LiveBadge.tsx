import type { DeskSnapshot } from '../desk/store';
import { since } from '../domain/time';
import { Badge } from './parts';

export const lastAnswer = ({ lastOk, now }: DeskSnapshot) =>
  lastOk === null ? '' : since(new Date(lastOk).toISOString(), now);

export function LiveBadge({ desk }: { desk: DeskSnapshot }) {
  const { down, lastOk, loaded, feed } = desk;
  if (down !== null)
    return (
      <Badge tone="warning">
        {lastOk === null ? 'Not connected' : `Not live since ${lastAnswer(desk)}`}
      </Badge>
    );
  if (!loaded) return <Badge>Connecting</Badge>;
  return feed ? <Badge tone="warning">No live prices</Badge> : <Badge tone="success">Live</Badge>;
}
