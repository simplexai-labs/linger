import {
  focusManager,
  QueryClient,
  QueryClientProvider,
} from "@tanstack/react-query";
import {
  act,
  cleanup,
  render,
  screen,
  fireEvent,
  waitFor,
} from "@testing-library/react";
import { MemoryRouter } from "react-router";
import {
  afterEach,
  beforeEach,
  describe,
  it,
  expect,
  vi,
  type Mock,
} from "vitest";
import {
  TeamHubError,
  TeamHubTransportError,
} from "@/features/teamhub/teamhub-error";
import { TeamHubRuntimeProvider } from "@/features/teamhub/teamhub-runtime";
import {
  createTestTeamHubRuntime,
  type TestTeamHubRuntime,
} from "@/test/teamhub-test-runtime";
import { SharedRoomHistoryPage } from "./shared-room-history-page";
let runtime: TestTeamHubRuntime;
// The fixtures carry only the fields the page reads.
let read: Mock<(...args: unknown[]) => Promise<unknown>>;
beforeEach(() => {
  runtime = createTestTeamHubRuntime();
  read = vi.spyOn(runtime.client.roomHistory, "read") as unknown as typeof read;
});
afterEach(() => {
  cleanup();
  focusManager.setFocused(undefined);
});

const token = `room_share_${"a".repeat(43)}`;
const message = {
  id: "message_1",
  position: 1,
  author: {
    id: "actor_1",
    tenant_id: "tenant_1",
    kind: "human",
    display_name: "Alice",
  },
  body: "**Snapshot** [Document](/t/tenant_1/documents/secret) [Website](https://example.com)",
  segments: [],
  created_at: "2026-09-21T00:00:00Z",
  attachments: [
    {
      id: "file_1",
      filename: "Private file.pdf",
      media_type: "application/pdf",
      size_bytes: 100,
    },
  ],
  card: { title: "Approval", description: "Details", status: "pending" },
};
const firstPage = {
  share: {
    room_name: "Snapshot Room",
    message_count: 2,
    created_at: message.created_at,
  },
  items: [message],
  next_after: 1,
};
const lastPage = {
  share: firstPage.share,
  items: [
    {
      ...message,
      id: "message_2",
      body: "Later in snapshot",
      attachments: [],
      card: undefined,
    },
  ],
  next_after: 0,
};
function open() {
  return render(
    <QueryClientProvider
      client={
        new QueryClient({ defaultOptions: { queries: { retry: false } } })
      }
    >
      <TeamHubRuntimeProvider runtime={runtime}>
        <MemoryRouter initialEntries={[`/shared-room-history#${token}`]}>
          <SharedRoomHistoryPage />
        </MemoryRouter>
      </TeamHubRuntimeProvider>
    </QueryClientProvider>,
  );
}
describe("shared Room history", () => {
  it("renders frozen Markdown and attachments without Room actions or internal links, and pages history", async () => {
    read.mockResolvedValueOnce(firstPage).mockResolvedValueOnce(lastPage);
    open();
    expect(await screen.findByText("Snapshot")).toHaveProperty(
      "tagName",
      "STRONG",
    );
    expect(screen.queryByRole("link", { name: "Document" })).toBeNull();
    expect(screen.getByRole("link", { name: "Website" })).toHaveAttribute(
      "rel",
      "noreferrer",
    );
    expect(screen.getByText("Private file.pdf")).toBeVisible();
    expect(screen.getByText("pending")).toBeVisible();
    expect(screen.queryByRole("textbox")).toBeNull();
    expect(
      screen.queryByRole("button", { name: /approve|send|discuss/i }),
    ).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Load more messages" }));
    expect(await screen.findByText("Later in snapshot")).toBeVisible();
    await waitFor(() =>
      expect(read).toHaveBeenLastCalledWith(token, 1, expect.any(AbortSignal)),
    );
  });
  it.each([
    new TeamHubTransportError(),
    ...[408, 429, 503].map(
      (status) => new TeamHubError({ status, code: "RETRY", message: "Retry" }),
    ),
  ])(
    "keeps loaded messages visible and retries the cursor after $name $status",
    async (error) => {
      read
        .mockResolvedValueOnce(firstPage)
        .mockRejectedValueOnce(error)
        .mockResolvedValueOnce(lastPage);
      open();

      const load = await screen.findByRole("button", {
        name: "Load more messages",
      });
      fireEvent.click(load);

      expect(await screen.findByRole("alert")).toHaveTextContent(
        "Could not load more messages",
      );
      expect(screen.getByText("Snapshot")).toBeVisible();

      fireEvent.click(load);
      expect(await screen.findByText("Later in snapshot")).toBeVisible();
      expect(screen.queryByRole("alert")).toBeNull();
      expect(read).toHaveBeenLastCalledWith(token, 1, expect.any(AbortSignal));
    },
  );

  it("keeps loaded pages during a failed focus refresh after a page error", async () => {
    let rejectRefresh: () => void;
    read
      .mockResolvedValueOnce(firstPage)
      .mockRejectedValueOnce(new TeamHubTransportError())
      .mockImplementationOnce(
        () =>
          new Promise<never>((_, reject) => {
            rejectRefresh = () => reject(new TeamHubTransportError());
          }),
      )
      .mockResolvedValueOnce(lastPage);
    open();

    fireEvent.click(
      await screen.findByRole("button", { name: "Load more messages" }),
    );
    await screen.findByRole("alert");

    await act(async () => {
      focusManager.setFocused(false);
      focusManager.setFocused(true);
    });
    await waitFor(() =>
      expect(read).toHaveBeenNthCalledWith(
        3,
        token,
        0,
        expect.any(AbortSignal),
      ),
    );
    expect(screen.getByText("Snapshot")).toBeVisible();

    await act(async () => rejectRefresh());
    expect(screen.getByText("Snapshot")).toBeVisible();
    const retry = screen.getByRole("button", { name: "Load more messages" });
    await waitFor(() => expect(retry).toBeEnabled());
    fireEvent.click(retry);

    expect(await screen.findByText("Later in snapshot")).toBeVisible();
    expect(read).toHaveBeenLastCalledWith(token, 1, expect.any(AbortSignal));
  });

  it("hides loaded snapshot content when the link is revoked during paging", async () => {
    read.mockResolvedValueOnce(firstPage).mockRejectedValueOnce(
      new TeamHubError({
        status: 404,
        code: "NOT_FOUND",
        message: "Not found",
      }),
    );
    open();

    fireEvent.click(
      await screen.findByRole("button", { name: "Load more messages" }),
    );

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "unavailable or has been revoked",
    );
    expect(screen.queryByText("Snapshot")).toBeNull();
    expect(screen.queryByText("Snapshot Room")).toBeNull();

    await act(async () => {
      focusManager.setFocused(false);
      focusManager.setFocused(true);
    });
    expect(read).toHaveBeenCalledTimes(2);
    expect(screen.queryByText("Snapshot")).toBeNull();
  });

  it("shows a friendly unavailable state without revealing private errors", async () => {
    read.mockRejectedValue(new Error("secret database error"));
    open();
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "unavailable or has been revoked",
    );
    expect(screen.queryByText("secret database error")).toBeNull();
  });
});
