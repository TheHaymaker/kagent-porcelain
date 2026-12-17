import { useId, useState } from "react";
import { Check, HelpCircle, Send } from "lucide-react";
import type { QuestionState } from "@/conversation/state";
import { Button } from "@/ui/Button";
import "./reply.css";

/**
 * An ask_user question, answered by the requester right here in the chat.
 * Its choices are buttons (plan item P2.14): one question with one answer
 * is sent by pressing a choice; several questions, or one that takes
 * several answers, are picked and then sent together. Typing an answer of
 * one's own always works.
 */
export function QuestionCard({
  question,
  disabled,
  onAnswer,
}: {
  question: QuestionState;
  disabled: boolean;
  onAnswer: (answers: string[][]) => void;
}) {
  const { request, answers } = question;
  const [picked, setPicked] = useState<string[][]>(() => request.questions.map(() => []));
  const [other, setOther] = useState<string[]>(() => request.questions.map(() => ""));
  const baseId = useId();

  if (answers) {
    return (
      <div className="question is-answered">
        <HelpCircle size={18} aria-hidden className="muted" />
        <div>
          {request.questions.map((q, i) => (
            <p key={i} className="question-answers">
              <span className="muted">{q.question}</span>
              {(answers[i] ?? []).length === 0 && <strong>No answer</strong>}
              {(answers[i] ?? []).map((a) => (
                <span key={a} className="question-choice is-picked">
                  <Check size={14} aria-hidden />
                  {a}
                </span>
              ))}
            </p>
          ))}
        </div>
      </div>
    );
  }

  // One question, one answer: a choice is the whole reply, so pressing it sends.
  const quick = request.questions.length === 1 && !request.questions[0]!.multiple;
  const final = request.questions.map((_, i) => {
    const typed = other[i]?.trim();
    return typed ? [...(picked[i] ?? []), typed] : (picked[i] ?? []);
  });
  const complete = final.every((a) => a.length > 0);

  return (
    <form
      className="question"
      onSubmit={(e) => {
        e.preventDefault();
        if (complete && !disabled) onAnswer(final);
      }}
    >
      <div className="question-head">
        <HelpCircle size={18} aria-hidden />
        <strong>{request.askedBy ? `${request.askedBy} has a question` : "A quick question"}</strong>
      </div>
      {request.questions.map((q, i) => (
        <fieldset key={i} className="question-field">
          <legend>{q.question}</legend>
          {q.choices.length > 0 && (
            <div className="question-choices">
              {q.choices.map((choice) => {
                const on = picked[i]?.includes(choice) ?? false;
                return (
                  <button
                    key={choice}
                    type="button"
                    className="question-choice"
                    aria-pressed={on}
                    disabled={disabled}
                    onClick={() => {
                      if (quick) return onAnswer([[choice]]);
                      setPicked((prev) => prev.map((p, j) => (j !== i ? p : q.multiple ? (on ? p.filter((c) => c !== choice) : [...p, choice]) : on ? [] : [choice])));
                    }}
                  >
                    {on && <Check size={14} aria-hidden />}
                    {choice}
                  </button>
                );
              })}
            </div>
          )}
          <div className="question-own">
            <label className="sr-only" htmlFor={`${baseId}-${i}-other`}>
              {q.choices.length ? "Or type your own answer" : "Your answer"}
            </label>
            <input
              id={`${baseId}-${i}-other`}
              className="input"
              placeholder={q.choices.length ? "Or type your own answer" : "Type your answer"}
              value={other[i] ?? ""}
              disabled={disabled}
              onChange={(e) => setOther((prev) => prev.map((o, j) => (j === i ? e.target.value : o)))}
            />
          </div>
        </fieldset>
      ))}
      {(!quick || (other[0] ?? "").trim() !== "" || request.questions[0]!.choices.length === 0) && (
        <div>
          <Button type="submit" variant="primary" icon={<Send size={16} />} disabled={disabled || !complete}>
            Send answer
          </Button>
        </div>
      )}
    </form>
  );
}
