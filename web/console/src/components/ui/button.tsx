import * as React from "react"
import { Button as ButtonPrimitive } from "@ui-sdk/react/button"
import { cva, type VariantProps } from "class-variance-authority"
import { cn } from "cn"

const buttonVariants = cva(
  "group/button inline-flex shrink-0 items-center justify-center rounded-sm border border-transparent bg-clip-padding text-sm font-normal whitespace-nowrap transition-colors outline-none select-none focus-visible:border-ring focus-visible:ring-3 focus-visible:ring-ring/25 disabled:pointer-events-none disabled:opacity-50 aria-invalid:border-destructive aria-invalid:ring-3 aria-invalid:ring-destructive/20 [&_svg]:pointer-events-none [&_svg]:shrink-0 [&_svg:not([class*='size-'])]:size-3.5",
  {
    variants: {
      variant: {
        default: "bg-primary text-primary-foreground hover:bg-primary/85",
        outline: "border-input bg-background text-strong hover:bg-muted aria-expanded:bg-muted",
        secondary: "bg-secondary text-secondary-foreground hover:bg-foreground/10 aria-expanded:bg-foreground/10",
        ghost: "hover:bg-accent hover:text-strong aria-expanded:bg-accent aria-expanded:text-strong",
        // destructive 用在确认弹窗里，danger 用在页面上
        destructive: "bg-red-700 text-white hover:bg-red-700/90 focus-visible:border-destructive focus-visible:ring-destructive/25",
        danger: "border-input bg-background text-destructive hover:bg-destructive/8 focus-visible:ring-destructive/25",
        link: "text-link underline-offset-3 hover:text-link-hover hover:underline",
      },
      size: {
        default: "h-7 gap-1.5 px-2.5 max-md:h-9 max-md:px-3",
        xs: "h-5.5 gap-1 px-1.5 text-xs [&_svg:not([class*='size-'])]:size-3",
        sm: "h-6.5 gap-1 px-2 text-xs max-md:h-8 [&_svg:not([class*='size-'])]:size-3",
        lg: "h-8 gap-1.5 px-3 max-md:h-10",
        icon: "size-7 max-md:size-9",
        "icon-xs": "size-5.5 [&_svg:not([class*='size-'])]:size-3",
        "icon-sm": "size-7",
        "icon-lg": "size-8",
      },
    },
    defaultVariants: {
      variant: "default",
      size: "default",
    },
  }
)

function Button({
  className,
  variant = "default",
  size = "default",
  ...props
}: React.ComponentProps<typeof ButtonPrimitive> &
  VariantProps<typeof buttonVariants>) {
  return (
    <ButtonPrimitive
      className={cn(buttonVariants({ variant, size, className }))}
      {...props}
    />
  )
}

export { Button, buttonVariants }
