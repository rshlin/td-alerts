import { useRef, type ReactNode } from 'react';

import { Icon } from './icons';
import { useFocusTrap } from './use-focus-trap';

interface DrawerProps {
  label: string;
  wide?: boolean;
  bodyClass?: string;
  onClose: () => void;
  // Escape goes there instead of closing.
  onBack?: () => void;
  children: ReactNode;
}

export function Drawer({ label, wide, bodyClass = '', onClose, onBack, children }: DrawerProps) {
  const box = useRef<HTMLElement>(null);
  useFocusTrap(box, true, onBack ?? onClose);
  return (
    <div className="td-layer">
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
    </div>
  );
}
