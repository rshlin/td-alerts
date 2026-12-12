import { useRef, type ReactNode } from 'react';

import { Icon } from './icons';
import { useFocusTrap } from './use-focus-trap';

interface DrawerProps {
  label: string;
  wide?: boolean;
  bodyClass?: string;
  // Another drawer is open over it: it stays as it is, out of sight.
  covered?: boolean;
  // Shown over the drawer, outside its scroll.
  over?: ReactNode;
  onClose: () => void;
  // Escape goes there instead of closing.
  onBack?: () => void;
  children: ReactNode;
}

export function Drawer(props: DrawerProps) {
  const { label, wide, bodyClass = '', covered = false, over, onClose, onBack, children } = props;
  const box = useRef<HTMLElement>(null);
  useFocusTrap(box, !covered, onBack ?? onClose);
  return (
    <div className="td-layer" data-covered={covered || undefined}>
      <div className="td-scrim" onClick={onClose} />
      <section
        ref={box}
        className="td-drawer"
        data-wide={wide || undefined}
        role="dialog"
        aria-modal="true"
        aria-label={label}
        tabIndex={-1}
      >
        <button type="button" className="td-x" aria-label="Close" onClick={onClose}>
          <Icon name="close" />
        </button>
        <div className={`td-drawer-body ${bodyClass}`.trim()}>{children}</div>
      </section>
      {over}
    </div>
  );
}
