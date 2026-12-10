// @vitest-environment jsdom
// Issue 30: a Drive's name is chosen by the Node when it adopts the Drive,
// and the Console could change only its tags. The same dialog now takes a
// name.
import "@/test/dom";
import { describe, expect, it, vi } from "vitest";
import { render, screen, fireEvent, waitFor } from "@testing-library/react";
import { TagsDialog } from "./StorageTab";

function open(onSave = vi.fn(async () => undefined), name?: string) {
  render(<TagsDialog title="Name and tags for Internal" description="" name={name} initial={["no-pool"]} suggestions={["no-pool", "fast"]} onSave={onSave} onClose={() => undefined} />);
  return onSave;
}
const save = () => screen.getByRole("button", { name: "Save" }) as HTMLButtonElement;

describe("a Drive's name and tags", () => {
  it("saves a new name with the tags as they are", async () => {
    const onSave = open(undefined, "Internal");
    expect(save().disabled).toBe(true);
    fireEvent.change(screen.getByLabelText("Name"), { target: { value: " Cedar " } });
    expect(save().disabled).toBe(false);
    fireEvent.click(save());
    await waitFor(() => expect(onSave).toHaveBeenCalledWith(["no-pool"], "Cedar"));
  });

  it("does not save an empty name, which the Node would take as no change", () => {
    open(undefined, "Internal");
    fireEvent.change(screen.getByLabelText("Name"), { target: { value: "  " } });
    expect(save().disabled).toBe(true);
  });

  it("saves changed tags under the name it had", async () => {
    const onSave = open(undefined, "Internal");
    fireEvent.click(screen.getByRole("button", { name: "no-pool" }));
    fireEvent.click(save());
    await waitFor(() => expect(onSave).toHaveBeenCalledWith([], "Internal"));
  });

  it("has no name field for a Space's tags", () => {
    open();
    expect(screen.queryByLabelText("Name")).toBeNull();
  });
});
