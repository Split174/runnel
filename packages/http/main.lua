return {actions = {request = function(ctx, i)
  local r = ctx.http.request(i)
  if i.expected_status and r.status ~= i.expected_status then
    error('HTTP status '..r.status..'; expected '..i.expected_status, 0)
  end
  return {outputs=r, summary='HTTP '..r.status}
end}}
