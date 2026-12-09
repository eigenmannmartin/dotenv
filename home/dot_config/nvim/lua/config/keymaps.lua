-- Keymaps are automatically loaded on the VeryLazy event
-- Default keymaps that are always set: https://github.com/LazyVim/LazyVim/blob/main/lua/lazyvim/config/keymaps.lua

-- Releasing a mouse selection copies it, as in any tmux pane: nvim takes the mouse, so
-- tmux's own copy-on-release never runs. A double/triple/quadruple click ends in
-- <2-/3-/4-LeftRelease>. A click begun in insert mode delivers its release there, before
-- the selection exists, so let it through and copy right after.
local function copy_selection()
  if vim.fn.mode():match("^[vV\22]") then
    vim.cmd('normal! "+ygv')
  end
end
for _, lhs in ipairs({ "<LeftRelease>", "<2-LeftRelease>", "<3-LeftRelease>", "<4-LeftRelease>" }) do
  vim.keymap.set("x", lhs, '"+ygv', { desc = "Copy mouse selection to clipboard" })
  vim.keymap.set("i", lhs, function()
    vim.schedule(copy_selection)
    return lhs
  end, { expr = true, desc = "Copy mouse selection to clipboard" })
end
