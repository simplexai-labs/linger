/** Extra lexical candidates read so the rerank can promote better covered ones. */
export const LEXICAL_RERANK_POOL_FACTOR = 4;

export interface IdfCoverageRow {
  matched_terms: number;
  term_count: number;
  idf_sum: number;
  total_idf: number;
}

export interface IdfScoreRow {
  score: number;
  idf_sum: number;
}

export function idfWeightedCoverage(
  row: IdfCoverageRow,
  tokenCount: number,
): number {
  if (row.term_count > 0 && row.matched_terms >= row.term_count) {
    return tokenCount;
  }
  return row.total_idf > 0
    ? (row.idf_sum / row.total_idf) * tokenCount
    : row.matched_terms;
}

/** Cap intra-bucket term-frequency boost so repeated common words or single-term spam cannot overtake higher-IDF rare hits. */
const TF_SATURATION_WEIGHT = 0.1;

/** Weight lexical rank by Robertson IDF with bounded TF saturation so repeated common-term spam cannot outrank rare hits within a bucket. */
export function idfWeightedScore(row: IdfScoreRow): number {
  if (row.idf_sum <= 0) return row.score;
  const tf = Math.max(0, row.score);
  return row.idf_sum * (1 + TF_SATURATION_WEIGHT * (tf / (1 + tf)));
}

/**
 * Lexical candidate order borrowed from OpenWiki's wiki retrieval: candidates
 * matching more distinct query terms rank first, in quarter buckets so that
 * the many overlapping Han bigrams of one query cannot dominate; within a
 * bucket the lexical score is boosted by the query terms found in the title.
 * The sort is stable, so equal candidates keep the database order.
 */
export function rerankLexicalCandidates<T>(
  rows: readonly T[],
  terms: readonly string[],
  fields: {
    matchedTerms: (row: T) => number;
    titleTerms: (row: T) => readonly string[];
    score: (row: T) => number;
  },
  limit: number,
): T[] {
  const unique = new Set(terms);
  if (unique.size === 0) return rows.slice(0, limit);
  const keyed = rows.map((row) => {
    const coverage = Math.min(1, fields.matchedTerms(row) / unique.size);
    const titleHits = new Set(
      fields.titleTerms(row).filter((term) => unique.has(term)),
    ).size;
    return {
      row,
      bucket: Math.floor(coverage * 4),
      score: fields.score(row) * (1 + titleHits / unique.size),
    };
  });
  keyed.sort((a, b) => b.bucket - a.bucket || b.score - a.score);
  return keyed.slice(0, limit).map(({ row }) => row);
}
