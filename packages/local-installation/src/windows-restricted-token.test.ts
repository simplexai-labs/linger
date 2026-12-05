import { expect, it } from "vitest";
import {
  WITHOUT_ADMINISTRATORS_SCRIPT,
  windowsCommandLine,
} from "./windows-restricted-token.js";

it("quotes only the arguments the C runtime would split or lose", () => {
  expect(
    windowsCommandLine("C:\\pg\\bin\\postgres.exe", ["-p", "15432", "-k", ""]),
  ).toBe('C:\\pg\\bin\\postgres.exe -p 15432 -k ""');
  expect(
    windowsCommandLine("C:\\Program Files\\pg\\postgres.exe", [
      "-D",
      "C:\\Users\\Nora\\Nouveau dossier é\\data\\",
      'say "hi"',
      'a\\"b',
      "trailing\\",
    ]),
  ).toBe(
    '"C:\\Program Files\\pg\\postgres.exe" -D "C:\\Users\\Nora\\Nouveau dossier é\\data\\\\" "say \\"hi\\"" "a\\\\\\"b" trailing\\',
  );
});

it("contains restricted child trees inside a non-inheritable kill-on-close Job Object", () => {
  expect(WITHOUT_ADMINISTRATORS_SCRIPT).toContain(
    "CreateJobObjectW(IntPtr.Zero, null)",
  );
  expect(WITHOUT_ADMINISTRATORS_SCRIPT).toContain(
    "JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE = 0x00002000u",
  );
  expect(WITHOUT_ADMINISTRATORS_SCRIPT).toContain(
    "JobObjectExtendedLimitInfoClass = 9",
  );
  expect(WITHOUT_ADMINISTRATORS_SCRIPT).not.toContain("BREAKAWAY");

  // Create suspended, assign to the job before resuming, and terminate the job on exit.
  const createIdx = WITHOUT_ADMINISTRATORS_SCRIPT.indexOf("CREATE_SUSPENDED,");
  const assignIdx = WITHOUT_ADMINISTRATORS_SCRIPT.indexOf(
    "AssignProcessToJobObject(job, child.hProcess)",
  );
  const resumeIdx = WITHOUT_ADMINISTRATORS_SCRIPT.indexOf(
    "ResumeThread(child.hThread)",
  );
  const terminateJobIdx = WITHOUT_ADMINISTRATORS_SCRIPT.indexOf(
    "TerminateJobObject(job, 1)",
  );
  expect(createIdx).toBeGreaterThan(-1);
  expect(assignIdx).toBeGreaterThan(createIdx);
  expect(resumeIdx).toBeGreaterThan(assignIdx);
  expect(terminateJobIdx).toBeGreaterThan(resumeIdx);
  expect(WITHOUT_ADMINISTRATORS_SCRIPT).toContain(
    "TerminateProcess(child.hProcess, 1)",
  );
});
