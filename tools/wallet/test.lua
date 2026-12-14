-- Run from tools/wallet. No game files or network required.
local screen, active, busy, calls, amount, shown = {openpak_wallet=true}, nil, false, 0, 129
PurchasePackScreen = { OnUpdate = function(self) self.ticks = (self.ticks or 0) + 1 end }
TheFrontEnd = { GetActiveScreen = function() return active end }
TheInventory = {
    HasDownloadedInventory = function() return true end,
    IsDownloadingInventory = function() return busy end,
    StartGetAllItems = function() busy = true calls = calls + 1 end,
    GetVirtualIAPCurrencyAmount = function() return amount end,
}
screen.virutal_currency_count = { SetCount = function(_, value) shown = value end }
dofile("refresh.lua")
local function step(dt) PurchasePackScreen.OnUpdate(screen, dt) end
step(30)
assert(calls == 0)
active = screen
step(0)
assert(calls == 1)
step(1)
assert(shown == nil)
busy = false
step(1)
assert(shown == 129)
step(29)
assert(calls == 2)
step(30)
assert(calls == 2)
amount, busy = 0, false
step(1)
assert(shown == 0)
screen.leaving = true
step(40)
assert(calls == 2)
screen = {}
active = screen
step(1)
assert(calls == 2 and screen.ticks == 1)
