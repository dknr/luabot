-- join: accept room invites only from whitelisted inviters.
-- The whitelist comes from the "luabot.join" section of the config file:
--   "luabot": { "join": { "whitelist": ["@dknr:caos.one"] } }
-- The invitee is the event's state_key; the inviter is the event sender.

local ALLOWED = (config and config.whitelist) or {}
if #ALLOWED == 0 then
  log.warn("join: no whitelist configured; will not accept invites")
end

local function allowed(sender)
  for _, user in ipairs(ALLOWED) do
    if user == sender then return true end
  end
  return false
end

on_event(function(evt)
  if evt.type ~= "m.room.member" then return end
  if evt.membership ~= "invite" then return end
  if evt.state_key ~= bot.user_id then return end
  if not allowed(evt.sender) then
    log.info("join: ignoring invite from", evt.sender, "to", evt.room_id)
    return
  end
  log.info("join: accepting invite from", evt.sender, "to", evt.room_id)
  bot.join(evt.room_id)
end)
