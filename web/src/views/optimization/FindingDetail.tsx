import { actionLabel, evidenceView, kubectlLine, retierView, trustFacts } from '@/lib/optimization';
import type { Recommendation } from '@/types/api';

export interface FindingDetailProps {
  finding: Recommendation;
}

/**
 * A finding's action line and evidence: for disk-retier the target, guidance and
 * priced candidates; for other kinds the facts and guidance. Either carries the AKS/bill/coverage
 * line and the `kubectl` line when there is one. Nothing when there is neither.
 * Detail text is untrusted and rendered as text only.
 */
export function FindingDetail({ finding }: FindingDetailProps): React.JSX.Element | null {
  const action = actionLabel(finding.action);
  const retier = retierView(finding);
  const evidence = evidenceView(finding);
  if (!action && !retier && !evidence) return null;
  const trust = trustFacts(finding);
  const kubectl = kubectlLine(finding);
  const trustLine = (
    <>
      {trust.length > 0 && <div className="f-trust">{trust.join(' · ')}</div>}
      {kubectl && (
        <div className="f-kubectl">
          <code>{kubectl}</code>
        </div>
      )}
    </>
  );
  return (
    <div className="f-detail">
      {action && <div className="f-action">Action: {action}</div>}
      {retier && (
        <>
          <div className="f-target">Target: {retier.target}</div>
          {trustLine}
          {retier.guidance && <p className="f-guidance">{retier.guidance}</p>}
          {retier.candidates.length > 0 && (
            <details className="f-cands">
              <summary>Candidates (USD / mo)</summary>
              <ul>
                {retier.candidates.map((c) => (
                  <li key={c.type}>
                    {c.label}: {c.outcome}
                  </li>
                ))}
              </ul>
            </details>
          )}
        </>
      )}
      {evidence && (
        <div className="f-evidence">
          {evidence.facts.length > 0 && <div className="f-facts">{evidence.facts.join(' · ')}</div>}
          {trustLine}
          {evidence.guidance && <p className="f-guidance">{evidence.guidance}</p>}
        </div>
      )}
      {/* An AKS finding whose detail has no known shape still shows its cluster. */}
      {!retier && !evidence && trustLine}
    </div>
  );
}
