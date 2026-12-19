/** Okapi BM25 with Lucene's non-negative Robertson IDF. No field boosts. */
export function searchBm25<T>(
  documents: readonly { value: T; text: string }[],
  query: string,
): Array<{ value: T; score: number; coverage: number }> {
  const terms = [...new Set(tokenizeSearchText(query))];
  if (terms.length === 0 || documents.length === 0) return [];
  const prepared = documents.map((document) => {
    const tokens = tokenizeSearchText(document.text);
    const frequencies = new Map<string, number>();
    for (const token of tokens) {
      frequencies.set(token, (frequencies.get(token) ?? 0) + 1);
    }
    return { ...document, frequencies, length: tokens.length };
  });
  const averageLength =
    prepared.reduce((sum, document) => sum + document.length, 0) /
    prepared.length;
  if (averageLength === 0) return [];
  const idfs = new Map(
    terms.map((term) => {
      const frequency = prepared.filter(({ frequencies }) =>
        frequencies.has(term),
      ).length;
      return [
        term,
        Math.log(1 + (prepared.length - frequency + 0.5) / (frequency + 0.5)),
      ];
    }),
  );
  return prepared
    .map(({ value, frequencies, length }) => {
      let score = 0;
      let matches = 0;
      for (const term of terms) {
        const frequency = frequencies.get(term) ?? 0;
        if (frequency === 0) continue;
        matches += 1;
        score +=
          (idfs.get(term)! * (frequency * 2.2)) /
          (frequency + 1.2 * (1 - 0.75 + (0.75 * length) / averageLength));
      }
      return { value, score, coverage: matches / terms.length };
    })
    .filter(({ score }) => score > 0)
    .sort((a, b) => b.score - a.score);
}

const SEARCH_STOPWORDS = new Set([
  "a",
  "about",
  "after",
  "again",
  "against",
  "all",
  "already",
  "also",
  "am",
  "among",
  "an",
  "and",
  "any",
  "are",
  "around",
  "as",
  "at",
  "be",
  "been",
  "before",
  "being",
  "between",
  "both",
  "but",
  "by",
  "can",
  "could",
  "did",
  "do",
  "does",
  "done",
  "during",
  "each",
  "else",
  "few",
  "for",
  "from",
  "had",
  "has",
  "have",
  "having",
  "he",
  "her",
  "here",
  "hers",
  "him",
  "his",
  "how",
  "i",
  "if",
  "in",
  "into",
  "is",
  "it",
  "its",
  "just",
  "like",
  "may",
  "me",
  "might",
  "mine",
  "more",
  "most",
  "must",
  "my",
  "now",
  "of",
  "on",
  "only",
  "or",
  "other",
  "our",
  "ours",
  "out",
  "over",
  "own",
  "same",
  "shall",
  "she",
  "should",
  "so",
  "some",
  "still",
  "such",
  "than",
  "that",
  "the",
  "their",
  "theirs",
  "them",
  "then",
  "there",
  "these",
  "they",
  "this",
  "those",
  "through",
  "to",
  "too",
  "under",
  "us",
  "very",
  "was",
  "we",
  "were",
  "what",
  "when",
  "where",
  "which",
  "who",
  "whom",
  "whose",
  "why",
  "will",
  "with",
  "without",
  "would",
  "yet",
  "you",
  "your",
  "yours",
  "\u7684",
  "\u4e86",
  "\u5417",
  "\u5462",
  "\u554a",
  "\u5427",
  "\u5440",
  "\u54c7",
  "\u662f",
  "\u5728",
  "\u6709",
  "\u548c",
  "\u4e0e",
  "\u6216",
  "\u53ca",
  "\u7740",
  "\u8fc7",
  "\u88ab",
  "\u628a",
  "\u5bf9",
  "\u4e8e",
  "\u4ece",
  "\u5411",
  "\u5230",
  "\u7ed9",
  "\u4e3a",
  "\u800c",
  "\u4f46",
  "\u5374",
  "\u4e5f",
  "\u90fd",
  "\u5c31",
  "\u624d",
  "\u5f88",
  "\u592a",
  "\u66f4",
  "\u6700",
  "\u8fd9",
  "\u90a3",
  "\u54ea",
  "\u6211",
  "\u4f60",
  "\u4ed6",
  "\u5979",
  "\u5b83",
  "\u4eec",
  "\u4ec0\u4e48",
  "\u600e\u4e48",
  "\u5982\u4f55",
  "\u4e3a\u4ec0\u4e48",
  "\u591a\u5c11",
  "\u54ea\u4e9b",
  "\u54ea\u4e2a",
  "\u54ea\u91cc",
  "\u4ec0\u4e48\u65f6\u5019",
  "\u65f6\u5019",
  "\u662f\u5426",
  "\u53ef\u4ee5",
  "\u8bf7\u95ee",
  "\u4e00\u4e0b",
  "\u4e0a\u6b21",
  "\u4e4b\u524d",
  "\u8bb0\u5f97",
  "\u5173\u4e8e",
  "\u6211\u4eec",
  "\u4f60\u4eec",
  "\u4ed6\u4eec",
  "\u8fd9\u91cc",
  "\u90a3\u91cc",
  "\u8fd9\u4e2a",
  "\u90a3\u4e2a",
]);

/** Drops high-frequency stopwords from query tokens, falling back when all match. */
export function filterSearchStopwords(tokens: readonly string[]): string[] {
  const filtered = tokens.filter((token) => !SEARCH_STOPWORDS.has(token));
  return filtered.length > 0 ? filtered : [...tokens];
}

/** One analyzer for query and corpus; preserve the existing mixed Han/Latin behavior. */
export function tokenizeSearchText(value: string): string[] {
  const normalized = value
    .normalize("NFKC")
    .toLowerCase()
    .replace(/([\p{Script=Han}])([\p{Script=Latin}\p{N}_])/gu, "$1 $2")
    .replace(/([\p{Script=Latin}\p{N}_])([\p{Script=Han}])/gu, "$1 $2");
  const tokens = normalized.split(/[^\p{L}\p{N}_]+/u).filter(Boolean);
  for (const sequence of normalized.match(/[\p{Script=Han}]+/gu) ?? []) {
    const characters = [...sequence];
    for (let i = 0; i + 1 < characters.length; i += 1) {
      tokens.push(`${characters[i]}${characters[i + 1]}`);
    }
  }
  return tokens;
}
