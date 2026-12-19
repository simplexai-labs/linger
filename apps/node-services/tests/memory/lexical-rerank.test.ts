import { describe, expect, it } from "vitest";

import {
  idfWeightedCoverage,
  idfWeightedScore,
  rerankLexicalCandidates,
} from "../../src/memory/search/lexical-rerank.js";

interface Row {
  id: string;
  matched: number;
  title: string[];
  score: number;
}
const fields = {
  matchedTerms: (row: Row) => row.matched,
  titleTerms: (row: Row) => row.title,
  score: (row: Row) => row.score,
};

describe("lexical candidate rerank", () => {
  it("ranks candidates covering more query terms above a higher repeated-term score", () => {
    const rows: Row[] = [
      { id: "repeats-acme", matched: 1, title: [], score: 0.9 },
      { id: "acme-budget", matched: 2, title: [], score: 0.2 },
    ];
    expect(
      rerankLexicalCandidates(rows, ["acme", "budget"], fields, 10).map(
        ({ id }) => id,
      ),
    ).toEqual(["acme-budget", "repeats-acme"]);
  });

  it("boosts title matches within the same coverage bucket", () => {
    const rows: Row[] = [
      { id: "body", matched: 2, title: ["notes"], score: 0.5 },
      { id: "titled", matched: 2, title: ["acme"], score: 0.4 },
    ];
    expect(
      rerankLexicalCandidates(rows, ["acme", "budget"], fields, 10).map(
        ({ id }) => id,
      ),
    ).toEqual(["titled", "body"]);
  });

  it("buckets coverage so near-equal coverage keeps the score order, and trims to the limit", () => {
    const terms = Array.from({ length: 8 }, (_, index) => `t${index}`);
    const rows: Row[] = [
      { id: "five", matched: 5, title: [], score: 0.9 },
      { id: "four", matched: 4, title: [], score: 0.1 },
      { id: "one", matched: 1, title: [], score: 1 },
    ];
    expect(
      rerankLexicalCandidates(rows, terms, fields, 2).map(({ id }) => id),
    ).toEqual(["five", "four"]);
  });

  it("keeps the database order without query terms", () => {
    const rows: Row[] = [
      { id: "a", matched: 0, title: [], score: 0.1 },
      { id: "b", matched: 0, title: [], score: 0.9 },
    ];
    expect(
      rerankLexicalCandidates(rows, [], fields, 10).map(({ id }) => id),
    ).toEqual(["a", "b"]);
  });

  it("weights coverage and intra-bucket score by Robertson IDF so rare hits beat repeated noise", () => {
    expect(
      idfWeightedCoverage(
        { matched_terms: 2, term_count: 2, idf_sum: 0.4, total_idf: 0.4 },
        5,
      ),
    ).toBe(5);
    expect(
      idfWeightedCoverage(
        { matched_terms: 1, term_count: 3, idf_sum: 4.5, total_idf: 5.0 },
        5,
      ),
    ).toBeCloseTo(4.5, 10);
    expect(
      idfWeightedCoverage(
        { matched_terms: 1, term_count: 0, idf_sum: 0, total_idf: 0 },
        5,
      ),
    ).toBe(1);

    const rareHit = {
      id: "rare",
      matched_terms: 1,
      term_count: 6,
      idf_sum: 5.0,
      total_idf: 25.0068,
      score: 0.1,
      title: [] as string[],
    };
    const commonSpam = {
      id: "spam",
      matched_terms: 1,
      term_count: 6,
      idf_sum: 0.0068,
      total_idf: 25.0068,
      score: 2.0,
      title: [] as string[],
    };
    expect(idfWeightedScore(rareHit)).toBeGreaterThan(
      idfWeightedScore(commonSpam),
    );
    expect(idfWeightedScore({ score: 0.4, idf_sum: 0 })).toBe(0.4);
    const ranked = rerankLexicalCandidates(
      [commonSpam, rareHit],
      ["t1", "t2", "t3", "t4", "t5", "common"],
      {
        matchedTerms: (row) => idfWeightedCoverage(row, 6),
        titleTerms: (row) => row.title,
        score: idfWeightedScore,
      },
      2,
    );
    expect(ranked.map(({ id }) => id)).toEqual(["rare", "spam"]);
  });
});
