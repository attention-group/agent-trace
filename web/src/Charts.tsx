import { useState } from "react";
import { ArrowUpRight, Layers3, Zap, FileOutput, Minimize2, Timer } from "lucide-react";
import {
  type Call,
  buckets,
  date,
  failures,
  duration,
  group,
  saved,
  sessionKey,
  size,
  sum,
  time,
  tools,
} from "./trace";

export const palette = ["#0aab91", "#5385ed", "#8766d7", "#f4ab53", "#e66e85", "#9da9bd"];

export function Metrics({ calls, local }: { calls: Call[]; local: boolean }) {
  const raw = sum(calls, "raw"),
    net = local ? 0 : saved(calls);
  const times = calls.flatMap((c) => (c.durationMs == null ? [] : [c.durationMs]));
  const known = calls.filter((c) => c.outputBytes != null).length;
  const cards: ReadonlyArray<readonly [typeof Timer, string, number | string, string]> = [
    [
      Layers3,
      "会话数",
      group(calls, sessionKey).length,
      new Set(calls.map((c) => c.agent)).size + " 种编程助手",
    ],
    [Zap, "工具调用", calls.length, failures(calls) + " 次失败"],
    local
      ? ([FileOutput, "日志输出", known ? size(raw) : "—", known + " 次有文本记录"] as const)
      : [FileOutput, "原始输出", size(raw), "返回 " + size(sum(calls, "returned"))],
    local
      ? ([
          Timer,
          "平均耗时",
          duration(
            times.length ? Math.round(times.reduce((a, b) => a + b, 0) / times.length) : undefined,
          ),
          times.length + " 次有耗时记录",
        ] as const)
      : [
          Minimize2,
          "输出节省率",
          raw ? ((net / raw) * 100).toFixed(1) + "%" : "—",
          "净减少 " + size(net),
        ],
  ] as const;
  return (
    <div className="metrics">
      {cards.map(([Icon, label, value, note], i) => (
        <section key={label}>
          <div className="flex">
            <span className="badge" style={{ color: palette[[1, 2, 3, 0][i]] }}>
              <Icon size={17} />
            </span>
            {label}
          </div>
          <div className="number">{value}</div>
          <small>{note}</small>
        </section>
      ))}
    </div>
  );
}

function Area({ calls, local }: { calls: Call[]; local: boolean }) {
  const bins = buckets(calls);
  const [hover, setHover] = useState<number>();
  const max = Math.max(...bins.flatMap((b) => [b.raw, b.returned]), 1);
  const unit = 2 ** Math.max(0, Math.floor(Math.log2(max / 4)) - 2);
  const ceiling = Math.ceil(max / (unit * 4)) * unit * 4;
  const x = (i: number) => (bins.length === 1 ? 50 : (100 * i) / (bins.length - 1));
  const y = (n: number) => 100 - (100 * n) / ceiling;
  const h = hover == null ? undefined : bins[hover];
  const long = calls[0].at - calls.at(-1)!.at > 86400000;
  return (
    <section className="chart">
      <div className="between">
        <h2>输出变化</h2>
        <div className="legend flex">
          <i />
          {local ? (
            "日志输出"
          ) : (
            <>
              原始输出
              <i />
              返回内容
            </>
          )}
        </div>
      </div>
      <div className="plot">
        {[0, 1, 2, 3, 4].map((i) => (
          <div style={{ bottom: 25 * i + "%" }} key={i} className="grid">
            <span>{i ? size((ceiling * i) / 4) : "0"}</span>
          </div>
        ))}
        <svg
          viewBox="0 0 100 100"
          preserveAspectRatio="none"
          role="img"
          aria-label={local ? "按时间统计日志输出字节" : "按时间统计原始输出和返回字节"}
        >
          {(["raw", "returned"] as const)
            .filter((k) => !local || k === "raw")
            .map((key, i) => {
              const pts = bins.map((b, j) => [x(j), y(b[key])]);
              let d = "M" + pts[0].join(" ");
              for (let j = 1; j < pts.length; j++) {
                const mid = (pts[j - 1][0] + pts[j][0]) / 2;
                d +=
                  " C" +
                  mid +
                  " " +
                  pts[j - 1][1] +
                  " " +
                  mid +
                  " " +
                  pts[j][1] +
                  " " +
                  pts[j].join(" ");
              }
              return (
                <g key={key}>
                  <defs>
                    <linearGradient id={key} x1="0" y1="0" x2="0" y2="1">
                      <stop stopColor={palette[i]} stopOpacity=".24" />
                      <stop offset="100%" stopColor={palette[i]} stopOpacity=".02" />
                    </linearGradient>
                  </defs>
                  {bins.length > 1 && <path d={d + " L100 100 H0 Z"} fill={"url(#" + key + ")"} />}
                  <path
                    d={d}
                    stroke={palette[i]}
                    vectorEffect="non-scaling-stroke"
                    strokeWidth="2.5"
                    fill="none"
                  />
                </g>
              );
            })}
        </svg>
        {bins.map((b, i) => (
          <div key={b.at} style={{ left: x(i) + "%" }} className="point">
            <b style={{ top: y(b.raw) + "%" }} />
            {!local && <b style={{ top: y(b.returned) + "%" }} />}
            {i % 2 === 0 && <span>{long ? date(b.at).slice(5) : time(b.at).slice(0, 5)}</span>}
          </div>
        ))}
        <div
          className="hit"
          onPointerLeave={() => setHover(undefined)}
          onPointerMove={(e) => {
            const rect = e.currentTarget.getBoundingClientRect();
            setHover(Math.round(((e.clientX - rect.left) / rect.width) * (bins.length - 1)));
          }}
        />
        {h && hover != null && (
          <div
            className="tip"
            style={{
              [x(hover) > 50 ? "right" : "left"]: Math.min(x(hover), 100 - x(hover)) + 2 + "%",
            }}
          >
            {date(h.at)} {time(h.at)} 起 · {h.count} 次<br />
            {local ? "日志输出" : "原始输出"}　{size(h.raw)}
            {!local && (
              <>
                <br />
                返回内容　{size(h.returned)}
              </>
            )}
          </div>
        )}
      </div>
    </section>
  );
}

export function Charts({
  calls,
  open,
  local,
}: {
  calls: Call[];
  local: boolean;
  open: (tool: string) => void;
}) {
  const groups = tools(calls);
  const entries = groups.slice(0, 5).map((g) => ({ name: g[0].tool, n: g.length }));
  if (groups.length > 5) entries.push({ name: "其他", n: groups.slice(5).flat().length });
  let from = 0;
  return (
    <div className="charts">
      <Area calls={calls} local={local} />
      <section className="distribution">
        <div className="between">
          <h2>工具分布</h2>
          <button className="icon" aria-label="打开工具分析" onClick={() => open("")}>
            <ArrowUpRight size={17} />
          </button>
        </div>
        <div className="breakdown">
          <div className="donut">
            <svg viewBox="0 0 100 100">
              {entries.map(({ n }, i) => {
                const start = from,
                  len = (n / calls.length) * 100;
                from += len;
                return (
                  <circle
                    key={i}
                    r="43"
                    cx="50"
                    cy="50"
                    stroke={palette[i]}
                    strokeWidth="11"
                    fill="none"
                    pathLength="100"
                    strokeDasharray={
                      Math.max(len * 0.85, len - (entries.length === 1 ? 0 : 0.7)) + " 100"
                    }
                    strokeDashoffset={-start}
                  />
                );
              })}
            </svg>
            <strong>{calls.length}</strong>
            <small>总调用</small>
          </div>
          <div className="tools">
            {entries.map(({ name, n }, i) => (
              <button key={i} onClick={() => open(i === 5 ? "" : name)}>
                <i style={{ background: palette[i] }} />
                <span>{name}</span>
                <strong>{n}</strong>
              </button>
            ))}
          </div>
        </div>
      </section>
    </div>
  );
}
