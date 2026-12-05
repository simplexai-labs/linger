import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, expect, it } from "vitest";

import { LocalRuntimeInstallGuidance } from "./local-runtime-install-guidance";

afterEach(cleanup);

it("links Stepcode install guidance to StepFun's official repository", () => {
  render(
    <LocalRuntimeInstallGuidance
      runtimeTypes={["stepcode"]}
      computerName="example-computer"
    />,
  );

  const link = screen.getByRole("link", {
    name: "its official GitHub repository",
  });
  expect(link).toHaveAttribute(
    "href",
    "https://github.com/stepfun-ai/Step-Code",
  );
  expect(link).toHaveAttribute("target", "_blank");
  expect(link).toHaveAttribute("rel", "noreferrer");
});
