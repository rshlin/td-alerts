import type { DeskSnapshot, DeskStore } from '../desk/store';
import { AlertDetail } from './AlertDetail';
import { Drawer } from './Drawer';
import { RulePage } from './RulePage';
import type { DrawerControl } from './use-drawer';

interface OpenDrawerProps {
  desk: DeskSnapshot;
  store: DeskStore;
  drawer: DrawerControl;
}

export function OpenDrawer({ desk, store, drawer }: OpenDrawerProps) {
  const { view, setView, openAlert, openRule, close, deleted } = drawer;
  const rule = view?.kind === 'alert' ? view.over : view;
  const alert = view?.kind === 'alert' && desk.alerts.find((a) => a.alert_id === view.id);
  const onBack = rule && alert ? () => setView(rule) : undefined;
  return (
    <>
      {rule && (
        <RulePage
          key={rule.id}
          desk={desk}
          store={store}
          id={rule.id}
          backtest={rule.backtest}
          covered={!!alert}
          onOpenAlert={openAlert}
          onClose={close}
          onDeleted={() => deleted(rule.id)}
        />
      )}
      {alert && (
        <Drawer key={alert.alert_id} label="Alert" onClose={close} onBack={onBack}>
          <AlertDetail desk={desk} alert={alert} onBack={onBack} onOpenRule={openRule} />
        </Drawer>
      )}
    </>
  );
}
