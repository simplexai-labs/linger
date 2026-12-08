import {
  createContext,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";

/** Attachment metadata the Desktop bridge can verify without a renderer path. */
export interface LocalPublishedFile {
  tenant_id: string;
  room_id: string;
  agent_id: string;
  filename: string;
  sha256: string;
  size_bytes: number;
}

interface PublishedFilesBridge {
  locate(
    file: LocalPublishedFile,
    action: "check" | "reveal",
  ): Promise<boolean>;
}

interface WindowWithPublishedFiles extends Window {
  lingerDesktop?: { publishedFiles?: PublishedFilesBridge };
}

export function getPublishedFilesBridge() {
  return typeof window === "undefined"
    ? undefined
    : (window as WindowWithPublishedFiles).lingerDesktop?.publishedFiles;
}

export const PublishedFileLookupAvailability = createContext<
  "ready" | "waiting" | "unavailable"
>("ready");

export function useLocalPublishedFile(
  file: LocalPublishedFile | undefined,
  waitForComputer: boolean,
) {
  const availability = useContext(PublishedFileLookupAvailability);
  const bridge = getPublishedFilesBridge();
  const { tenant_id, room_id, agent_id, filename, sha256, size_bytes } =
    file ?? {};
  const request = useMemo(
    () =>
      tenant_id &&
      room_id &&
      agent_id &&
      filename &&
      sha256 &&
      size_bytes !== undefined
        ? { tenant_id, room_id, agent_id, filename, sha256, size_bytes }
        : undefined,
    [tenant_id, room_id, agent_id, filename, sha256, size_bytes],
  );
  const container = useRef<HTMLDivElement>(null);
  const [checked, setChecked] = useState<{
    request: LocalPublishedFile;
    found: boolean;
  }>();

  useEffect(() => {
    // An early IPC timeout only means the Computer is still starting.
    if (!request || !bridge || availability !== "ready") return;
    let active = true;
    let started = false;
    const check = () => {
      if (started) return;
      started = true;
      const complete = (found: boolean) => {
        if (active) setChecked({ request, found });
      };
      void bridge
        .locate(request, "check")
        .then(complete, () => complete(false));
    };
    // Checking only nearby file cards keeps disk reads off Room startup.
    const observer =
      typeof IntersectionObserver === "undefined"
        ? undefined
        : new IntersectionObserver(
            (entries) => {
              if (!entries.some((entry) => entry.isIntersecting)) return;
              observer?.disconnect();
              check();
            },
            { rootMargin: "300px" },
          );
    if (observer && container.current) observer.observe(container.current);
    else check();
    return () => {
      active = false;
      observer?.disconnect();
    };
  }, [availability, bridge, request]);

  const found =
    checked && checked.request === request ? checked.found : undefined;
  const reveal =
    availability === "ready" && request && bridge && found
      ? () => {
          // The original might have changed while the conversation was open.
          const forget = () =>
            setChecked((current) =>
              current?.request === request
                ? { request, found: false }
                : current,
            );
          void bridge.locate(request, "reveal").then((found) => {
            if (!found) forget();
          }, forget);
        }
      : undefined;

  const checking = Boolean(
    bridge &&
    ((availability === "waiting" && waitForComputer) ||
      (availability === "ready" && request && found === undefined)),
  );
  return { checking, container, reveal };
}
