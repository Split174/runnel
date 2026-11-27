return {
  get=function(ctx,c,k) return ctx.objects.filesystem('get',c,k) end,
  put=function(ctx,c,k,v,o)
    if next(o) then ctx.fail('unsupported','Conditional operations are not supported') end
    return ctx.objects.filesystem('put',c,k,v)
  end,
  delete=function(ctx,c,k,o)
    if next(o) then ctx.fail('unsupported','Conditional operations are not supported') end
    return ctx.objects.filesystem('delete',c,k)
  end,
  list=function(ctx,c,p,cursor,limit) return ctx.objects.filesystem('list',c,p,cursor,limit) end
}
