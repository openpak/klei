local function update_wallet(screen, dt)
    if not screen.openpak_wallet or screen.leaving or TheFrontEnd:GetActiveScreen() ~= screen then return end
    if screen.openpak_pending then
        if TheInventory:IsDownloadingInventory() then return end
        screen.openpak_pending = nil
        if TheInventory:HasDownloadedInventory() and screen.virutal_currency_count then
            local amount = TheInventory:GetVirtualIAPCurrencyAmount()
            if amount and amount ~= screen.bolts then
                screen.virutal_currency_count:SetCount(amount, true)
                screen.bolts = amount
            end
        end
    end
    screen.openpak_delay = (screen.openpak_delay or 0) - dt
    if screen.openpak_delay > 0 then return end
    screen.openpak_delay = 30
    if not TheInventory:HasDownloadedInventory() then return end
    if not TheInventory:IsDownloadingInventory() then TheInventory:StartGetAllItems() end
    screen.openpak_pending = true
end

local previous_update = PurchasePackScreen.OnUpdate
function PurchasePackScreen:OnUpdate(dt)
    previous_update(self, dt)
    if not self.openpak_disabled then
        local ok = pcall(update_wallet, self, dt)
        if not ok then self.openpak_disabled = true end
    end
end
