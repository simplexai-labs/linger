// Non-ASCII punctuation can separate adjacent URLs without whitespace.
const bareLink =
  /(?<![a-z\d_@])(?:https?:\/\/|www\.)(?:(?!(?=[^\p{ASCII}])\p{P})[^\s<>"`])+/giu;

/** Find visible URL ranges without changing the editable draft. */
export function findComposerBareLinks(text: string) {
  return Array.from(text.matchAll(bareLink)).flatMap(
    ({ 0: candidate, index: start }) => {
      const url = candidate.replace(/[.,!?;:\]]+$/, "");
      if (!URL.canParse(/^www\./i.test(url) ? "http://" + url : url)) return [];
      return [{ start, end: start + url.length }];
    },
  );
}
