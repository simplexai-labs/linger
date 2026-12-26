import type { AnswerRecord, Arm } from "./answer.js";
import type { Judgment } from "./judge.js";

export interface BenchmarkAnswer {
  case_id: string;
  arm: Arm;
  round: number;
  type: string;
  unanswerable: boolean;
  record?: AnswerRecord;
  judgment?: Judgment;
  error?: string;
}

export interface ArmSummary {
  rounds: number[];
  mean: number;
  min: number;
  max: number;
  errors: number;
  by_type: Record<string, number>;
  answerable?: number;
  abstention?: number;
  tokens: { prompt: number; completion: number };
  seconds_per_answer: number;
  tool_calls_per_answer: number;
}

const isCorrect = (answer: BenchmarkAnswer): boolean =>
  answer.judgment?.correct === true;

export function summarizeAnswers(
  answers: readonly BenchmarkAnswer[],
  cases: number,
): Record<string, ArmSummary> {
  const result: Record<string, ArmSummary> = {};
  for (const arm of [...new Set(answers.map((answer) => answer.arm))].sort()) {
    const own = answers.filter((answer) => answer.arm === arm);
    const roundNumbers = [...new Set(own.map((answer) => answer.round))].sort(
      (a, b) => a - b,
    );
    const accuracy = roundNumbers.map(
      (round) =>
        own.filter((answer) => answer.round === round && isCorrect(answer))
          .length / cases,
    );
    const types = [...new Set(own.map((answer) => answer.type))].sort();
    const answered = own.filter((answer) => answer.record);
    const answerable = own.filter((answer) => !answer.unanswerable);
    const abstention = own.filter((answer) => answer.unanswerable);
    result[arm] = {
      rounds: accuracy,
      mean: accuracy.reduce((sum, value) => sum + value, 0) / accuracy.length,
      min: Math.min(...accuracy),
      max: Math.max(...accuracy),
      errors: own.filter((answer) => answer.error).length,
      by_type: Object.fromEntries(
        types.map((type) => {
          const typed = own.filter((answer) => answer.type === type);
          return [type, typed.filter(isCorrect).length / typed.length];
        }),
      ),
      ...(answerable.length
        ? {
            answerable: answerable.filter(isCorrect).length / answerable.length,
          }
        : {}),
      ...(abstention.length
        ? {
            abstention: abstention.filter(isCorrect).length / abstention.length,
          }
        : {}),
      tokens: {
        prompt: answered.reduce(
          (sum, answer) => sum + answer.record!.usage.prompt,
          0,
        ),
        completion: answered.reduce(
          (sum, answer) => sum + answer.record!.usage.completion,
          0,
        ),
      },
      seconds_per_answer:
        answered.reduce((sum, answer) => sum + answer.record!.seconds, 0) /
        Math.max(1, answered.length),
      tool_calls_per_answer:
        answered.reduce(
          (sum, answer) => sum + answer.record!.tool_calls.length,
          0,
        ) / Math.max(1, answered.length),
    };
  }
  return result;
}
