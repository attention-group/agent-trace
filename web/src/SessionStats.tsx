import { Gauge } from "lucide-react";
import { statsCells, type SessionStats } from "./stats";
import "./review.css";

/** Whole-session summary card; numbers carry explicit Token, byte and cost units. */
export function SessionStatsCards({ stats }: { stats: SessionStats }) {
  const cells = statsCells(stats);
  return (
    <section className="review-box session-stats" aria-label="整段会话统计">
      <div className="between">
        <h2 className="flex">
          <Gauge size={17} />
          整段会话统计
        </h2>
        <small>整段口径 · 不随分页变化</small>
      </div>
      <div className="stats-grid">
        {cells.map(({ label, value }) => (
          <div key={label}>
            {label}
            <strong>{value}</strong>
          </div>
        ))}
      </div>
    </section>
  );
}
