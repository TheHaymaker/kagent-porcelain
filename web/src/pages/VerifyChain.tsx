import { useState } from "react";
import { ShieldAlert, ShieldCheck } from "lucide-react";
import { api } from "@/api/clients";
import { friendlyError } from "@/api/errors";
import type { VerifyChainResponse } from "@/gen/workbench/v1/audit_pb";
import { Button } from "@/ui/Button";

/**
 * Walks the audit trail's hash chain on the server (AuditService.VerifyChain)
 * and says whether every link holds, or where the first break is. Auditors
 * and platform engineers only; the server refuses anyone else.
 */
export function VerifyChain() {
  const [busy, setBusy] = useState(false);
  const [result, setResult] = useState<VerifyChainResponse>();
  const [error, setError] = useState<string>();
  const verify = async () => {
    setBusy(true);
    setError(undefined);
    try {
      setResult(await api.audit.verifyChain({}));
    } catch (err) {
      setResult(undefined);
      setError(friendlyError(err));
    } finally {
      setBusy(false);
    }
  };
  return (
    <div className="verify-chain">
      <Button icon={<ShieldCheck size={16} />} busy={busy} onClick={() => void verify()}>
        Verify integrity
      </Button>
      <div aria-live="polite">
        {error && <p className="verify-result verify-bad small">{error}</p>}
        {result?.ok && (
          <p className="verify-result verify-ok small">
            <ShieldCheck size={16} aria-hidden />
            <span>
              Intact: all {result.checked.toLocaleString()} events link up, to #{result.headSeq.toString()}{" "}
              <code title={result.headHash}>{result.headHash.slice(0, 12)}</code>.
            </span>
          </p>
        )}
        {result && !result.ok && (
          <p className="verify-result verify-bad small" role="alert">
            <ShieldAlert size={16} aria-hidden />
            <span>
              Broken{result.brokenAtSeq ? ` at event #${result.brokenAtSeq.toString()}` : ""}
              {result.brokenEventId && (
                <>
                  {" "}
                  (<code>{result.brokenEventId}</code>)
                </>
              )}
              : {result.reason || "a link does not match"}. {result.checked.toLocaleString()} events checked.
            </span>
          </p>
        )}
      </div>
    </div>
  );
}
