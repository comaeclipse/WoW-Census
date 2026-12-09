local _, ns = ...
if ns.disabled then return end
local bankOpen = false
local function Safe(value) return not (issecretvalue and issecretvalue(value)) end
local function Current()
    if not ns.charKey then return end
    AltsForeverInventoryDB = AltsForeverInventoryDB or { chars = {} }
    AltsForeverInventoryDB.chars = AltsForeverInventoryDB.chars or {}
    local chars = AltsForeverInventoryDB.chars
    chars[ns.charKey] = chars[ns.charKey] or { slots = {} }
    return chars[ns.charKey]
end

local function Containers(which)
    local saved = Current()
    if not saved then return end
    saved.slots = saved.slots or {}
    for _, bag in ipairs(which == "bank" and ns.BANK_TABS or ns.CARRIED_BAGS) do
        local slots = {}
        for slot = 1, C_Container.GetContainerNumSlots(bag) do
            local info = C_Container.GetContainerItemInfo(bag, slot)
            if info and Safe(info.itemID) and Safe(info.stackCount) and info.itemID then
                local link = Safe(info.hyperlink) and info.hyperlink or nil
                local bound = Safe(info.isBound) and info.isBound
                if type(bound) ~= "boolean" and ItemLocation and ItemLocation.CreateFromBagAndSlot and C_Item.IsBound then
                    local ok, value = pcall(C_Item.IsBound, ItemLocation:CreateFromBagAndSlot(bag, slot))
                    if ok and Safe(value) and type(value) == "boolean" then bound = value end
                end
                slots[slot] = { id = info.itemID, count = info.stackCount,
                    link = link, variant = ns.InventoryLedger.Variant(link, info.itemID),
                    bound = type(bound) == "boolean" and bound or nil }
                -- Lua's and/or would erase false, which means explicitly unbound.
                if bound == false then slots[slot].bound = false end
            end
        end
        saved.slots[bag] = slots
    end
    saved[which .. "At"] = time()
end

local function Gear()
    local saved = Current()
    if not saved then return end
    local gear, complete = {}, true
    for slot = 1, 19 do
        local id, link = GetInventoryItemID("player", slot), GetInventoryItemLink("player", slot)
        if not Safe(id) or not Safe(link) then complete = false
        elseif id then
            if not link or tonumber(link:match("item:(%d+)")) ~= id then complete = false
            else gear[slot] = link end
        end
    end
    saved.gear, saved.gearComplete, saved.equipAt = gear, complete, time()
end

ns.On("PLAYER_LOGIN", function() Containers("bags"); Gear() end)
ns.On("BAG_UPDATE_DELAYED", function()
    Containers("bags")
    if bankOpen then Containers("bank") end
    ns.version = ns.version + 1
end)
ns.On("BANKFRAME_OPENED", function() bankOpen = true; Containers("bank") end)
ns.On("BANKFRAME_CLOSED", function() bankOpen = false end)
ns.On("PLAYER_EQUIPMENT_CHANGED", Gear)
-- The base collector deliberately skips logout, when the client can report empty gear.
