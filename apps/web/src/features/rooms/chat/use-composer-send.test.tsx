import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import {
  createHttpTeamHubClient,
  createTeamHubIdempotencyKey,
} from "@/features/teamhub/teamhub-client";
import {
  teamHubErrorResponse,
  TeamHubTestServer,
  type TestRouteHandler,
} from "@/test/teamhub-test-server";
import { MessageComposer, type MessageComposition } from "./message-composer";
import { roomMessageSender } from "./room-message-sender";

describe("useComposerSend with roomMessageSender", () => {
  it("allows removing a staged attachment and resending with a rotated key after a 400 refusal", async () => {
    const server = new TeamHubTestServer();
    const uploadMessageAttachment = vi
      .fn()
      .mockResolvedValueOnce({ id: "upload-a" })
      .mockResolvedValueOnce({ id: "upload-b" });
    const cancelUpload = vi.fn<TestRouteHandler>(() => undefined);
    const createMessage = vi
      .fn<TestRouteHandler>()
      .mockImplementationOnce(() =>
        teamHubErrorResponse(400, "BAD_REQUEST", "Invalid message body."),
      )
      .mockImplementationOnce(() => committedMessage("Edited draft"));
    server.on("POST", "/v0/rooms/{roomId}/messages", createMessage);
    server.on(
      "DELETE",
      "/v0/rooms/{roomId}/message-attachment-uploads/{attachmentUploadId}",
      cancelUpload,
    );
    const { api } = createHttpTeamHubClient({
      fetchRequest: server.fetch,
      onAuthenticationRequired: () => undefined,
    });
    const sender = roomMessageSender({ api, uploadMessageAttachment });

    async function handleSend(value: MessageComposition) {
      await sender.createMessage({
        attachments: value.attachmentInputs ?? [],
        body: value.body,
        idempotencyKey:
          value.attachmentIdempotencyKey ?? createTeamHubIdempotencyKey(),
        mentions: value.mentions,
        roomId: "room-1",
      });
    }

    render(
      <MessageComposer
        attachmentEnabled
        onCancelAttachment={(input) =>
          sender.cancelAttachment({ ...input, roomId: "room-1" })
        }
        onSend={handleSend}
        onStageAttachment={(input) =>
          sender.stageAttachment({ ...input, roomId: "room-1" })
        }
      />,
    );

    const fileA = new File(["a"], "a.txt", { type: "text/plain" });
    const fileB = new File(["b"], "b.txt", { type: "text/plain" });
    fireEvent.change(screen.getByLabelText("Choose message attachments"), {
      target: { files: [fileA, fileB] },
    });

    await screen.findByRole("button", { name: "Remove a.txt" });
    await screen.findByRole("button", { name: "Remove b.txt" });
    await waitFor(() =>
      expect(
        screen.getByRole("button", { name: "Send message" }),
      ).toBeEnabled(),
    );

    const editor = screen.getByLabelText("Message Room");
    fireEvent.change(editor, { target: { value: "Bad draft" } });
    fireEvent.click(screen.getByRole("button", { name: "Send message" }));

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Invalid message body.",
    );

    // Removing the first attachment after a confirmed 4xx must DELETE its staged upload.
    fireEvent.click(screen.getByRole("button", { name: "Remove a.txt" }));
    await waitFor(() => expect(cancelUpload).toHaveBeenCalledTimes(1));
    expect(cancelUpload).toHaveBeenCalledWith(
      expect.objectContaining({
        params: { attachmentUploadId: "upload-a", roomId: "room-1" },
      }),
    );

    // Editing the body and resending reuses upload-b with a rotated HTTP Idempotency-Key.
    fireEvent.change(editor, { target: { value: "Edited draft" } });
    fireEvent.click(screen.getByRole("button", { name: "Send message" }));

    await waitFor(() => expect(createMessage).toHaveBeenCalledTimes(2));
    expect(uploadMessageAttachment).toHaveBeenCalledTimes(2);
    const keys = server
      .requestsTo("POST", "/v0/rooms/{roomId}/messages")
      .map((request) => request.headers.get("Idempotency-Key"));
    expect(keys).toHaveLength(2);
    expect(keys[0]).toBeTruthy();
    expect(keys[1]).not.toBe(keys[0]);
    expect(createMessage.mock.calls[1]?.[0].body).toMatchObject({
      attachment_upload_ids: ["upload-b"],
      raw_message: "Edited draft",
    });
  });

  it("does not delete staged uploads when removing an attachment after an ambiguous 500 error", async () => {
    const server = new TeamHubTestServer();
    const uploadMessageAttachment = vi
      .fn()
      .mockResolvedValueOnce({ id: "upload-a" });
    const cancelUpload = vi.fn<TestRouteHandler>(() => undefined);
    const createMessage = vi
      .fn<TestRouteHandler>()
      .mockImplementationOnce(() =>
        teamHubErrorResponse(500, "INTERNAL_ERROR", "Temporary server error."),
      );
    server.on("POST", "/v0/rooms/{roomId}/messages", createMessage);
    server.on(
      "DELETE",
      "/v0/rooms/{roomId}/message-attachment-uploads/{attachmentUploadId}",
      cancelUpload,
    );
    const { api } = createHttpTeamHubClient({
      fetchRequest: server.fetch,
      onAuthenticationRequired: () => undefined,
    });
    const sender = roomMessageSender({ api, uploadMessageAttachment });

    async function handleSend(value: MessageComposition) {
      await sender.createMessage({
        attachments: value.attachmentInputs ?? [],
        body: value.body,
        idempotencyKey:
          value.attachmentIdempotencyKey ?? createTeamHubIdempotencyKey(),
        mentions: value.mentions,
        roomId: "room-1",
      });
    }

    render(
      <MessageComposer
        attachmentEnabled
        onCancelAttachment={(input) =>
          sender.cancelAttachment({ ...input, roomId: "room-1" })
        }
        onSend={handleSend}
        onStageAttachment={(input) =>
          sender.stageAttachment({ ...input, roomId: "room-1" })
        }
      />,
    );

    fireEvent.change(screen.getByLabelText("Choose message attachments"), {
      target: { files: [new File(["a"], "a.txt", { type: "text/plain" })] },
    });
    await screen.findByRole("button", { name: "Remove a.txt" });
    await waitFor(() =>
      expect(
        screen.getByRole("button", { name: "Send message" }),
      ).toBeEnabled(),
    );

    fireEvent.change(screen.getByLabelText("Message Room"), {
      target: { value: "Uncertain draft" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Send message" }));
    expect(await screen.findByRole("alert")).toBeVisible();

    fireEvent.click(screen.getByRole("button", { name: "Remove a.txt" }));
    await waitFor(() => expect(screen.queryByText("a.txt")).toBeNull());
    expect(cancelUpload).not.toHaveBeenCalled();
  });
});

function committedMessage(rawMessage: string) {
  return {
    attachments: [],
    author: {
      display_name: "Alice",
      id: "actor-1",
      kind: "human" as const,
      tenant_id: "tenant-1",
    },
    created_at: "2026-08-03T10:00:00Z",
    id: "message-1",
    raw_message: rawMessage,
    room_id: "room-1",
    segments: [{ content: rawMessage, type: "text" as const }],
    tenant_id: "tenant-1",
  };
}
