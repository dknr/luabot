-- ping: reply "pong" to "!ping". Smoke-test script.
on_message(function(evt)
  if evt.body == "!ping" then
    bot.reply(evt, { body = "pong" })
  end
end)
