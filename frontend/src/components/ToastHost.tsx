import React from 'react';
import { useToasts } from '../lib/runtimeStores';

export const ToastHost: React.FC = React.memo(() => {
  const toasts = useToasts();
  if (toasts.length === 0) return null;
  return (
    <div className="toast-stack" aria-live="polite">
      {toasts.map((t) => (
        <div key={t.id} className="toast-pill">
          {t.text}
        </div>
      ))}
    </div>
  );
});
