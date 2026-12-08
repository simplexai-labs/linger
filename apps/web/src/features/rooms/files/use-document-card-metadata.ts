import { useQueries } from "@tanstack/react-query";
import type { TeamHubClient } from "@/features/teamhub/teamhub-client";
import { teamHubData } from "@/features/teamhub/teamhub-api";
import type {
  TeamHubDocument,
  TeamHubMessage,
} from "@/features/teamhub/teamhub-types";
import { documentQueryKey } from "../room-queries";
import type { DocumentCardMetadata } from "./document-card-metadata";
import { getPublishedFilesBridge } from "./use-local-published-file";

export function documentCardVersionQueryKey(
  tenantId: string,
  documentId: string,
  versionId: string,
) {
  return [
    "teamhub",
    tenantId,
    "document-card-version",
    documentId,
    versionId,
  ] as const;
}

export function useDocumentCardMetadata(
  client: Pick<TeamHubClient, "api">,
  tenantId: string,
  documents: Array<
    Pick<
      TeamHubDocument,
      "id" | "title" | "format" | "representation_format" | "current_version"
    >
  >,
  messages: Array<
    Pick<TeamHubMessage, "segments"> &
      Partial<Pick<TeamHubMessage, "attachments" | "author">>
  >,
  options: { documentsPending?: boolean } = {},
): Record<string, DocumentCardMetadata> {
  const referencedIds = new Set<string>();
  const agentDocumentIds = new Set<string>();
  const supportsLocalLookup = Boolean(getPublishedFilesBridge());
  for (const message of messages) {
    for (const attachment of message.attachments ?? []) {
      referencedIds.add(attachment.document_id);
    }
    for (const segment of message.segments) {
      if (segment.type === "document" || segment.type === "file") {
        referencedIds.add(segment.document_id);
      }
      if (
        supportsLocalLookup &&
        message.author?.kind === "agent" &&
        segment.type === "document"
      ) {
        agentDocumentIds.add(segment.document_id);
      }
    }
  }
  const knownIds = new Set(documents.map((document) => document.id));
  const missingIds = [...referencedIds].filter((id) => !knownIds.has(id));
  const missingDocuments = useQueries({
    queries: missingIds.map((id) => ({
      enabled: !options.documentsPending,
      queryKey: documentQueryKey(tenantId, id),
      queryFn: async () => {
        const document = await teamHubData(
          client.api.GET("/v0/documents/{documentId}", {
            params: { path: { documentId: id } },
          }),
        );
        if (document.id !== id || document.tenant_id !== tenantId)
          throw new Error("Document metadata does not match the current Space");
        return document;
      },
      staleTime: 10_000,
      retry: false,
    })),
  });
  const availableDocuments = [
    ...documents,
    ...missingDocuments.flatMap((result) => (result.data ? [result.data] : [])),
  ];
  const versionDocuments = availableDocuments.filter(
    (document) =>
      referencedIds.has(document.id) &&
      document.format !== "blocknote" &&
      document.representation_format === "binary" &&
      document.current_version,
  );
  // An imported online Document keeps the original Agent upload in version history.
  const importedDocuments = availableDocuments.filter(
    (document) =>
      document.format === "blocknote" && agentDocumentIds.has(document.id),
  );
  const importedVersions = useQueries({
    queries: importedDocuments.map(({ id }) => ({
      queryKey: ["teamhub", tenantId, "document-card-imported-version", id],
      queryFn: async () => {
        const history = await teamHubData(
          client.api.GET("/v0/documents/{documentId}/versions", {
            params: { path: { documentId: id }, query: { limit: 2 } },
          }),
        );
        const [version] = history.items;
        return !history.page.has_more &&
          history.items.length === 1 &&
          version?.document_id === id &&
          version.source === "agent_publication" &&
          version.representation_format === "markdown"
          ? version
          : null;
      },
      staleTime: 60_000,
      retry: false,
    })),
  });
  return useQueries({
    queries: versionDocuments.map((document) => ({
      queryKey: documentCardVersionQueryKey(
        tenantId,
        document.id,
        document.current_version!.id,
      ),
      queryFn: async () => {
        const version = await teamHubData(
          client.api.GET("/v0/document-versions/{documentVersionId}", {
            params: {
              path: { documentVersionId: document.current_version!.id },
            },
          }),
        );
        if (
          version.document_id !== document.id ||
          version.id !== document.current_version!.id
        ) {
          throw new Error(
            "Document version does not match the current Document",
          );
        }
        return version;
      },
      staleTime: 60_000,
      retry: false,
    })),
    combine: (results) => {
      const metadata: Record<string, DocumentCardMetadata> = Object.fromEntries(
        availableDocuments.map((document) => [document.id, document]),
      );
      versionDocuments.forEach((document, index) => {
        metadata[document.id] = { ...document, version: results[index]?.data };
      });
      importedDocuments.forEach((document, index) => {
        metadata[document.id] = {
          ...document,
          importedVersion: importedVersions[index]?.data ?? undefined,
        };
      });
      return metadata;
    },
  });
}
