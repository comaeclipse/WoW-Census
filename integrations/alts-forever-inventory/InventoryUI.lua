local _, ns = ...
if ns.disabled then return end
local M = ns.InventoryLedger
local W, H, COLS, ROWS, STEP = 1010, 636, 10, 7, 56
local frame, search, recipient, footer, empty, detail, tooltip
local cells, categoryButtons, filterButtons = {}, {}, {}
local groups, filtered, chars = {}, {}, {}
local category, mode, target, page, selected = "gear", "all", nil, 0, nil
local version, craftVersion, upgradeVersion, dirty = -1, -1, -1, true
local Refresh, Paint, Details, ItemTooltip
local ACCESS = { owned = "In this character's bags", transferable = "Can transfer", blocked = "Cannot transfer", unknown = "Transfer unknown" }
local COLORS = { keep = {0.3,0.9,0.55}, review = {1,0.75,0.25}, vendor = {0.65,0.7,0.8}, auction = {0.4,0.7,1} }
local GREEN, GREY, RED, GOLD = "|cff55dd88", "|cffb4b7c0", "|cffff8888", "|cffffcc66"
local function Text(parent, font, x, y, width, height)
    local t = parent:CreateFontString(nil, "OVERLAY", font or "GameFontHighlightSmall")
    t:SetPoint("TOPLEFT", x, y); t:SetSize(width, height or 24)
    t:SetJustifyH("LEFT"); t:SetJustifyV("TOP"); return t
end
local function Button(parent, title, x, y, width, action)
    local b = CreateFrame("Button", nil, parent, "UIPanelButtonTemplate")
    b:SetPoint("TOPLEFT", x, y); b:SetSize(width, 24); b:SetText(title)
    b:SetScript("OnClick", action); return b
end
local function When(at) return type(at) == "number" and date("%b %d %H:%M", at) or "not recorded" end
local function Color(r)
    if r.usable == false then return RED end
    if r.upgrade then return GREEN end
    if r.pending or r.usable == nil then return GOLD end
    return GREY
end
local function SetDetails(lines)
    detail:SetText(table.concat(lines, "\n"))
    detail:SetHeight(math.max(400, detail:GetStringHeight() + 12))
    detail:GetParent():SetHeight(detail:GetHeight())
end
Details = function(g)
    selected = g and g.variant
    if not g then
        SetDetails({ "|cffffd36aHover an item to check your alts.|r", "", "Click an item to keep its details here.", "",
            "Only items in your characters' bags appear here. Equipped items are used for comparisons only.", "",
            "Green dot: keep / upgrade", "Gold dot: needs review", "Blue dot: auction candidate", "Grey dot: vendor candidate", "",
            "Sale suggestions use saved gear, not auction prices. Nothing is sold or mailed automatically." })
        return
    end
    local code, label, reason = M.Advice(g)
    local lines = { "|cffffd36a" .. g.name .. "|r  x" .. g.total, "", label, GREY .. reason .. "|r", "", "|cffffd36aIn bags|r" }
    for _, s in ipairs(g.sources) do
        lines[#lines + 1] = s.key .. ": " .. s.count .. " - " .. s.location
        lines[#lines + 1] = GREY .. (s.scanned and "Scanned " or "Character last seen ") .. When(s.at) .. "|r"
    end
    if g.category == "gear" then
        lines[#lines + 1] = ""; lines[#lines + 1] = "|cffffd36aYour characters|r"
        for _, e in ipairs(chars) do
            if not target or target == e.key then
                local r = M.Assess(g, e.key)
                lines[#lines + 1] = e.key .. " - " .. (e.c.level or "?") .. " " .. (e.c.class or "")
                lines[#lines + 1] = Color(r) .. r.text .. "|r"
                lines[#lines + 1] = GREY .. ACCESS[r.access] .. "|r"
                if r.replaced then lines[#lines + 1] = "Wearing: " .. r.replaced end
                if r.offhand then lines[#lines + 1] = "Off hand: " .. r.offhand end
                if r.note and ns.SetNote then lines[#lines + 1] = ns.SetNote(r.note, true) end
                lines[#lines + 1] = ""
            end
        end
    end
    SetDetails(lines)
end
ItemTooltip = function(cell)
    local g = cell.group
    if not g then return end
    tooltip:SetOwner(cell, "ANCHOR_RIGHT"); tooltip:ClearLines(); tooltip:SetHyperlink(g.link)
    tooltip:AddLine(" ")
    local code, label, reason = M.Advice(g)
    local color = COLORS[code]
    tooltip:AddLine(label, color[1], color[2], color[3], true)
    tooltip:AddLine(reason, 0.8, 0.82, 0.86, true)
    if g.category ~= "gear" and M.AddUseLines then M.AddUseLines(tooltip,g.id,g.link) end
    if g.category == "gear" then
        tooltip:AddLine(" "); tooltip:AddLine("Who can use this?", 1, 0.83, 0.4)
        for _, e in ipairs(chars) do
            if not target or target == e.key then
                local r = M.Assess(g, e.key)
                tooltip:AddLine(e.key .. ": " .. Color(r) .. r.text .. "|r", 1, 1, 1, true)
                if r.usable ~= false then tooltip:AddLine("  " .. ACCESS[r.access], 0.7, 0.72, 0.78, true) end
            end
        end
    end
    tooltip:AddLine(" "); tooltip:AddLine("In bags", 1, 0.83, 0.4)
    local holders = {}
    for _, s in ipairs(g.sources) do holders[s.key] = (holders[s.key] or 0) + s.count end
    for _, e in ipairs(chars) do
        if holders[e.key] then tooltip:AddDoubleLine(e.key, tostring(holders[e.key]), 0.85,0.85,0.85,1,1,1) end
    end
    tooltip:AddLine("Click for locations and replacement gear. Shift-click to link.", 0.7,0.72,0.78,true)
    tooltip:Show()
end
Paint = function()
    local perPage = COLS * ROWS
    page = math.max(0, math.min(page, math.max(0, math.ceil(#filtered / perPage) - 1)))
    for i, cell in ipairs(cells) do
        local g = filtered[page * perPage + i]
        cell.group = g; cell:SetShown(g ~= nil)
        if g then
            cell.icon:SetTexture(g.icon or "Interface\\Icons\\INV_Misc_QuestionMark")
            cell.count:SetText(g.total > 1 and tostring(g.total) or "")
            local r,gc,b = 0.5,0.5,0.5
            if GetItemQualityColor and g.quality then r,gc,b = GetItemQualityColor(g.quality) end
            cell:SetBackdropBorderColor(r,gc,b,1)
            local code = M.Advice(g); local color = COLORS[code]
            cell.dot:SetColorTexture(color[1],color[2],color[3],1)
            cell.selection:SetShown(selected == g.variant)
        end
    end
    empty:SetShown(#filtered == 0)
    for key, b in pairs(categoryButtons) do if key == category then b:LockHighlight() else b:UnlockHighlight() end end
    for key, b in pairs(filterButtons) do if key == mode then b:LockHighlight() else b:UnlockHighlight() end end
    footer:SetText(string.format("%d item variants | Page %d of %d | Bags only across %d characters", #filtered,
        #filtered > 0 and page + 1 or 0, math.ceil(#filtered / perPage), #chars))
end
Refresh = function(rebuild)
    if not (frame and frame:IsShown() and ns.db and ns.char) then return end
    if rebuild then
        groups, chars = M.Build(), M.Characters()
        version, craftVersion, upgradeVersion, dirty = ns.version, ns.craftVersion, ns.UpgradesVersion(), false
        if target and not ns.db.chars[target] then target = nil; recipient:SetText("For: all characters") end
    end
    filtered = M.Filter(groups, search:GetText(), mode, target, category)
    local picked
    for _, g in ipairs(filtered) do if g.variant == selected then picked = g; break end end
    Details(picked); Paint()
end
local function PickRecipient(self)
    local function Pick(key)
        target = key; recipient:SetText(key and ("For: " .. key) or "For: all characters"); page = 0; Refresh(false)
    end
    if MenuUtil and MenuUtil.CreateContextMenu then
        MenuUtil.CreateContextMenu(self, function(_, root)
            root:CreateTitle("Show gear for")
            root:CreateRadio("All characters", function() return not target end, function() Pick(nil) end)
            for _, e in ipairs(chars) do
                local key = e.key
                root:CreateRadio(key, function() return target == key end, function() Pick(key) end)
            end
        end)
    else
        local index = 0; for i,e in ipairs(chars) do if e.key == target then index = i end end
        Pick(chars[index + 1] and chars[index + 1].key or nil)
    end
end
local function CreateWindow()
    frame = CreateFrame("Frame", "AltsForeverInventoryFrame", UIParent, "BackdropTemplate")
    frame:SetSize(W,H); frame:SetPoint("CENTER"); frame:SetFrameStrata("HIGH")
    frame:SetScale(math.min(1, (UIParent:GetWidth()-32)/W, (UIParent:GetHeight()-32)/H))
    -- Solid texture: the old dialog artwork has alpha, making text unreadable.
    frame:SetBackdrop({bgFile="Interface\\Buttons\\WHITE8X8",edgeFile="Interface\\Tooltips\\UI-Tooltip-Border",edgeSize=16,insets={left=4,right=4,top=4,bottom=4}})
    frame:SetBackdropColor(0.025,0.03,0.04,1); frame:SetBackdropBorderColor(0.35,0.38,0.44,1)
    frame.background=frame:CreateTexture(nil,"BACKGROUND"); frame.background:SetPoint("TOPLEFT",4,-4); frame.background:SetPoint("BOTTOMRIGHT",-4,4)
    frame.background:SetColorTexture(0.025,0.03,0.04,1)
    frame:SetMovable(true); frame:EnableMouse(true); frame:SetClampedToScreen(true)
    frame:RegisterForDrag("LeftButton"); frame:SetScript("OnDragStart",frame.StartMoving); frame:SetScript("OnDragStop",frame.StopMovingOrSizing)
    Text(frame,"GameFontNormalLarge",18,-16,880,24):SetText("Alts Forever - Bags & Upgrades")
    local close=CreateFrame("Button",nil,frame,"UIPanelCloseButton"); close:SetPoint("TOPRIGHT",-2,-2)
    search=CreateFrame("EditBox",nil,frame,"InputBoxTemplate"); search:SetPoint("TOPLEFT",26,-52); search:SetSize(235,24); search:SetAutoFocus(false)
    search:SetMaxLetters(120); search:SetScript("OnEscapePressed",function(self) self:ClearFocus() end)
    search:SetScript("OnTextChanged",function() page=0; Refresh(false) end)
    Text(frame,"GameFontDisableSmall",26,-78,240,16):SetText("Search items in your alts' bags")
    recipient=Button(frame,"For: all characters",280,-52,240,PickRecipient)
    Button(frame,"Refresh",532,-52,86,function() Refresh(true) end)
    Button(frame,"Upgrade weights",637,-52,155,function() if ns.ShowWeights then ns.ShowWeights() end end)
    for i,entry in ipairs({{"gear","Gear"},{"materials","Materials"},{"other","Other"},{"all","All bags"}}) do
        local key=entry[1]
        categoryButtons[key]=Button(frame,entry[2],20+(i-1)*145,-105,137,function() category=key; page=0; Refresh(false) end)
    end
    for i,entry in ipairs({{"all","All items"},{"upgrades","Upgrades"},{"sell","Sell candidates"}}) do
        local key=entry[1]
        filterButtons[key]=Button(frame,entry[2],20+(i-1)*145,-139,137,function() mode=key; page=0; Refresh(false) end)
    end
    local body=CreateFrame("Frame",nil,frame); body:SetPoint("TOPLEFT",20,-182); body:SetSize(COLS*STEP,ROWS*STEP)
    body:EnableMouseWheel(true); body:SetScript("OnMouseWheel",function(_,delta) page=page-delta; Paint() end)
    for i=1,COLS*ROWS do
        local cell=CreateFrame("Button",nil,body,"BackdropTemplate"); cells[i]=cell
        cell:SetPoint("TOPLEFT",((i-1)%COLS)*STEP,-math.floor((i-1)/COLS)*STEP); cell:SetSize(48,48)
        cell:SetBackdrop({bgFile="Interface\\Buttons\\WHITE8X8",edgeFile="Interface\\Tooltips\\UI-Tooltip-Border",edgeSize=10})
        cell:SetBackdropColor(0.07,0.08,0.1,1)
        cell.icon=cell:CreateTexture(nil,"ARTWORK"); cell.icon:SetPoint("TOPLEFT",4,-4); cell.icon:SetSize(40,40); cell.icon:SetTexCoord(0.06,0.94,0.06,0.94)
        cell.count=Text(cell,"NumberFontNormal",2,-30,42,16); cell.count:SetJustifyH("RIGHT")
        cell.dot=cell:CreateTexture(nil,"OVERLAY"); cell.dot:SetPoint("TOPRIGHT",-3,-3); cell.dot:SetSize(8,8)
        cell.selection=cell:CreateTexture(nil,"OVERLAY"); cell.selection:SetAllPoints(); cell.selection:SetColorTexture(0.35,0.7,1,0.25)
        cell:SetHighlightTexture("Interface\\Buttons\\ButtonHilight-Square")
        cell:SetScript("OnEnter",ItemTooltip); cell:SetScript("OnLeave",function() tooltip:Hide() end)
        cell:SetScript("OnClick",function(self)
            if IsShiftKeyDown() then ChatEdit_InsertLink(self.group.link) else Details(self.group); Paint() end
        end)
        cell:EnableMouseWheel(true); cell:SetScript("OnMouseWheel",function(_,delta) tooltip:Hide(); page=page-delta; Paint() end)
    end
    empty=Text(body,"GameFontHighlight",20,-60,520,80)
    empty:SetText("No bag items match.\nTry another category or filter, or log into your alts to record their bags.")
    Text(frame,"GameFontNormal",616,-112,365,22):SetText("Item details")
    local scroll=CreateFrame("ScrollFrame",nil,frame,"UIPanelScrollFrameTemplate"); scroll:SetPoint("TOPLEFT",616,-142); scroll:SetSize(355,428)
    local child=CreateFrame("Frame",nil,scroll); child:SetSize(349,430); scroll:SetScrollChild(child)
    detail=Text(child,nil,0,0,342,430); detail:SetWordWrap(true)
    local divider=frame:CreateTexture(nil,"ARTWORK"); divider:SetPoint("TOPLEFT",595,-108); divider:SetSize(1,470); divider:SetColorTexture(0.25,0.28,0.34,1)
    footer=Text(frame,"GameFontHighlightSmall",20,-582,600,18)
    Button(frame,"< Previous",708,-580,130,function() page=page-1; tooltip:Hide(); Paint() end)
    Button(frame,"Next >",845,-580,130,function() page=page+1; tooltip:Hide(); Paint() end)
    Text(frame,"GameFontDisableSmall",20,-612,970,18):SetText("Hover for alt eligibility and upgrades. Click for details. Sell suggestions need review; missing data is never marked safe.")
    tooltip=CreateFrame("GameTooltip","AltsForeverInventoryTooltip",UIParent,"GameTooltipTemplate"); tooltip:SetFrameStrata("TOOLTIP")
    ns.EscapeCloses(frame)
    frame:SetScript("OnShow",function() Refresh(true) end)
    frame:SetScript("OnHide",function() tooltip:Hide(); search:ClearFocus() end)
    local elapsed=0
    frame:SetScript("OnUpdate",function(_,dt)
        elapsed=elapsed+dt; if elapsed<0.5 then return end; elapsed=0
        if dirty or version~=ns.version or craftVersion~=ns.craftVersion or upgradeVersion~=ns.UpgradesVersion() then Refresh(true) end
    end)
end
function ns.ToggleInventoryLedger()
    if not (ns.db and ns.char) then return end
    if not frame then CreateWindow(); Refresh(true); return end
    if frame:IsShown() then frame:Hide() else frame:Show(); frame:Raise() end
end
local oldSlash=SlashCmdList.ALTSFOREVER
SlashCmdList.ALTSFOREVER=function(msg)
    local cmd=msg:match("^%s*(%S+)")
    if cmd and (cmd:lower()=="inventory" or cmd:lower()=="ledger") then ns.ToggleInventoryLedger() else oldSlash(msg) end
end
SLASH_ALTSFOREVERINVENTORY1="/afi"
SlashCmdList.ALTSFOREVERINVENTORY=ns.ToggleInventoryLedger
local oldOverview=ns.ToggleOverview
ns.ToggleOverview=function(...)
    oldOverview(...)
    local overview=_G.AltsForeverFrame
    if overview and not overview.inventoryLedgerButton then
        local b=Button(overview,"Bags & Upgrades",20,-5,175,ns.ToggleInventoryLedger)
        b:ClearAllPoints(); b:SetPoint("BOTTOM",overview,"TOP",0,3); overview.inventoryLedgerButton=b
    end
end
ns.On("GET_ITEM_INFO_RECEIVED",function() dirty=true end)
ns.On("PLAYER_EQUIPMENT_CHANGED",function() dirty=true end)
