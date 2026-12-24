import { FileDiff } from "lucide-react";
import { Files } from "./SessionReview";
import type { Call } from "./trace";

// 复盘组件（A）：文件修改与差异回看。
// 分析组件 SessionReview（B）在主入口单独挂载，两者共享调用与稳定键。
export function ReviewPanel({ calls }: { calls: Call[] }) {
  const count = calls.reduce((n, c) => n + (c.files?.length ?? 0), 0);
  return (
    <section className="review-box" data-module="review">
      <h2 className="flex">
        <FileDiff size={17} />
        文件修改 <small>{count} 条</small>
      </h2>
      <Files calls={calls} />
    </section>
  );
}
