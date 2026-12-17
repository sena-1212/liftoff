import type { ReactNode } from 'react';
import css from './Flow.module.css';

/** 앱의 구성을 왼쪽에서 오른쪽으로 잇는 그림. 좁은 화면에서는 위에서 아래로 잇는다. */
export function Flow({ children }: { children: ReactNode }) {
  return <div className={css.flow}>{children}</div>;
}

/** 묶음 하나. 앞 묶음과 첫 카드끼리 선으로 이어진다. */
export function FlowGroup({ title, children }: { title: string; children: ReactNode }) {
  return (
    <div className={css.group}>
      <p className={css.groupTitle} lang="en">
        {title}
      </p>
      {children}
    </div>
  );
}

interface FlowCardProps {
  icon: ReactNode;
  title: string;
  detail?: string;
  children: ReactNode;
}

export function FlowCard({ icon, title, detail, children }: FlowCardProps) {
  return (
    <div className={css.card}>
      <p className={css.cardTitle}>
        {icon}
        {title}
        {detail && <span title={detail}>{detail}</span>}
      </p>
      <dl>{children}</dl>
    </div>
  );
}

interface FlowRowProps {
  icon: ReactNode;
  label: string;
  children: ReactNode;
}

export function FlowRow({ icon, label, children }: FlowRowProps) {
  return (
    <div className={css.row}>
      <dt>
        {icon}
        {label}
      </dt>
      <dd>{children}</dd>
    </div>
  );
}
